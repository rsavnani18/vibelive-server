package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"github.com/rsavnani18/vibelive-server/internal/ledger"
)

func paginateUserLedger(
	c *gin.Context,
	uid string,
	subcollection string,
	directionFilter string, // "all", "credit", or "debit"
) ([]ledger.LedgerEntry, string, bool, error) {
	limit := parseChunkLimit(c.Query("limit"))
	cursorStr := strings.TrimSpace(c.Query("cursor"))

	ctx := c.Request.Context()
	colRef := config.FirestoreClient.Collection("users").Doc(uid).Collection(subcollection)

	items := make([]ledger.LedgerEntry, 0, limit)
	var currentCursor time.Time
	hasCursor := false

	if cursorStr != "" {
		parsed, err := time.Parse(time.RFC3339Nano, cursorStr)
		if err != nil {
			return nil, "", false, err
		}
		currentCursor = parsed
		hasCursor = true
	}

	batchSize := limit + 1
	if directionFilter != "all" {
		batchSize = 40
	}

	var lastScannedCursor string
	exhausted := false

	// Uses single-field createdAt index so filtering by credit/debit never requires a manual composite index
	for round := 0; round < 5 && len(items) < limit && !exhausted; round++ {
		q := colRef.OrderBy("createdAt", firestore.Desc)
		if hasCursor {
			q = q.StartAfter(currentCursor)
		}

		docs, err := q.Limit(batchSize).Documents(ctx).GetAll()
		if err != nil {
			return nil, "", false, err
		}

		if len(docs) < batchSize {
			exhausted = true
		}

		for _, d := range docs {
			var entry ledger.LedgerEntry
			if err := d.DataTo(&entry); err != nil {
				continue
			}
			entry.ID = d.Ref.ID

			if !entry.CreatedAt.IsZero() {
				currentCursor = entry.CreatedAt
				hasCursor = true
				lastScannedCursor = entry.CreatedAt.UTC().Format(time.RFC3339Nano)
			}

			if directionFilter != "all" && entry.Direction != directionFilter {
				continue
			}

			items = append(items, entry)
			if len(items) == limit {
				break
			}
		}
	}

	hasMore := !exhausted && lastScannedCursor != ""
	if !hasMore {
		lastScannedCursor = ""
	}

	return items, lastScannedCursor, hasMore, nil
}

// GET /api/v1/wallet/diamonds/ledger?filter=all|credit|debit&limit=20&cursor=... (Protected)
func GetDiamondsLedger(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	filter := strings.ToLower(strings.TrimSpace(c.Query("filter")))
	if filter != "credit" && filter != "debit" {
		filter = "all"
	}

	items, nextCursor, hasMore, err := paginateUserLedger(c, user.UID, "diamond_ledger", filter)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unable to load diamonds ledger"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"walletBalance": user.WalletBalance,
		"items":         items,
		"nextCursor":    nextCursor,
		"hasMore":       hasMore,
	})
}

// GET /api/v1/wallet/beans/ledger?filter=all|credit|debit&limit=20&cursor=... (Protected)
func GetBeansLedger(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	filter := strings.ToLower(strings.TrimSpace(c.Query("filter")))
	if filter != "credit" && filter != "debit" {
		filter = "all"
	}

	items, nextCursor, hasMore, err := paginateUserLedger(c, user.UID, "bean_ledger", filter)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unable to load beans ledger"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"earningsBalance": user.EarningsBalance,
		"walletBalance":   user.WalletBalance,
		"packages":        ledger.ExchangePackages,
		"items":           items,
		"nextCursor":      nextCursor,
		"hasMore":         hasMore,
	})
}

// POST /api/v1/wallet/beans/exchange (Protected - Fixed-Package Atomic Beans -> Diamonds Exchange)
func ExchangeBeans(c *gin.Context) {
	_, user, ok := loadActiveUserForSettings(c)
	if !ok {
		return
	}

	var req struct {
		PackageID string `json:"packageId" binding:"required"`
		RequestID string `json:"requestId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please select a valid exchange package"})
		return
	}

	pkg, newBeans, newDiamonds, beanEntry, diamondEntry, err := ledger.ExchangeBeansToDiamonds(
		c.Request.Context(),
		user.UID,
		req.PackageID,
		req.RequestID,
	)
	if err != nil {
		if errors.Is(err, ledger.ErrInvalidExchangePack) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid exchange package selected"})
			return
		}
		if errors.Is(err, ledger.ErrInsufficientBeans) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Insufficient Beans balance for this exchange card"})
			return
		}
		if errors.Is(err, ledger.ErrDuplicateReference) {
			c.JSON(http.StatusConflict, gin.H{"error": "This exchange request has already been processed"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to complete exchange"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":         "Beans exchanged successfully",
		"package":         pkg,
		"earningsBalance": newBeans,
		"walletBalance":   newDiamonds,
		"beanEntry":       beanEntry,
		"diamondEntry":    diamondEntry,
	})
}

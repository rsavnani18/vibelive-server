package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/rsavnani18/vibelive-server/internal/config"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	ErrInsufficientDiamonds = errors.New("insufficient diamond balance")
	ErrInsufficientBeans    = errors.New("insufficient beans balance")
	ErrInvalidExchangePack  = errors.New("invalid beans exchange package")
	ErrInvalidAmount        = errors.New("amount must be greater than zero")
	ErrDuplicateReference   = errors.New("duplicate transaction reference")
)

// Diamond Ledger Entry Types (Credits & Debits)
const (
	// Debits (-)
	DiamondTxGiftSent         = "gift_sent"         // Sent gift to user (username, userId, giftName, amount)
	DiamondTxBackpackPurchase = "backpack_purchase" // Purchased frame / entry effect / backpack item
	DiamondTxPartyBoost       = "party_boost"       // 10,000 diamonds deduction for 24h top party room rank
	DiamondTxGameBet          = "game_bet"          // Bet placed in a mini-game
	DiamondTxAdminDebit       = "admin_debit"       // Admin deduction with reason

	// Credits (+)
	DiamondTxBeansExchange = "beans_exchange" // Converted Beans -> Diamonds
	DiamondTxGameTip       = "game_tip"       // Game seat tip credit
	DiamondTxGameWin       = "game_win"       // Game winning credit
	DiamondTxRewardCredit  = "reward_credit"  // Daily 24h check-in reward or Party time-spend reward
	DiamondTxAdminCredit   = "admin_credit"   // Admin credit with reason
	DiamondTxSellerCredit  = "seller_credit"  // Official Diamonds Seller recharge credit
)

// Bean Ledger Entry Types (Credits & Debits)
const (
	BeanTxGiftReceived  = "gift_received"  // Beans earned from received gifts
	BeanTxBeansExchange = "beans_exchange" // Beans deducted upon exchanging to Diamonds
)

type ExchangePackage struct {
	ID               string `json:"id"`
	BeansCost        int64  `json:"beansCost"`
	DiamondsCredited int64  `json:"diamondsCredited"`
	BonusDiamonds    int64  `json:"bonusDiamonds"`
	Tag              string `json:"tag,omitempty"`
}

// Authoritative 6 Fixed Beans -> Diamonds Exchange Slabs (Min 5,000 -> Max 1,00,000)
var ExchangePackages = []ExchangePackage{
	{
		ID:               "pack_5k",
		BeansCost:        5000,
		DiamondsCredited: 1000,
		BonusDiamonds:    0,
		Tag:              "Min Pack",
	},
	{
		ID:               "pack_10k",
		BeansCost:        10000,
		DiamondsCredited: 2200,
		BonusDiamonds:    200,
		Tag:              "+200 Bonus",
	},
	{
		ID:               "pack_25k",
		BeansCost:        25000,
		DiamondsCredited: 6000,
		BonusDiamonds:    1000,
		Tag:              "+1K Bonus",
	},
	{
		ID:               "pack_50k",
		BeansCost:        50000,
		DiamondsCredited: 13000,
		BonusDiamonds:    3000,
		Tag:              "Popular",
	},
	{
		ID:               "pack_75k",
		BeansCost:        75000,
		DiamondsCredited: 21000,
		BonusDiamonds:    6000,
		Tag:              "+6K Bonus",
	},
	{
		ID:               "pack_100k",
		BeansCost:        100000,
		DiamondsCredited: 30000,
		BonusDiamonds:    10000,
		Tag:              "Best Value",
	},
}

func FindExchangePackage(id string) (ExchangePackage, bool) {
	cleanID := strings.TrimSpace(id)
	for _, pkg := range ExchangePackages {
		if pkg.ID == cleanID {
			return pkg, true
		}
	}
	return ExchangePackage{}, false
}

type LedgerEntry struct {
	ID           string            `firestore:"-" json:"id"`
	Direction    string            `firestore:"direction" json:"direction"` // "credit" or "debit"
	Type         string            `firestore:"type" json:"type"`
	Title        string            `firestore:"title" json:"title"`
	Subtitle     string            `firestore:"subtitle" json:"subtitle"`
	Amount       int64             `firestore:"amount" json:"amount"`
	BalanceAfter int64             `firestore:"balanceAfter" json:"balanceAfter"`
	ReferenceID  string            `firestore:"referenceId,omitempty" json:"referenceId,omitempty"`
	Meta         map[string]string `firestore:"meta,omitempty" json:"meta,omitempty"`
	CreatedAt    time.Time         `firestore:"createdAt" json:"createdAt"`
}

type DiamondTxInput struct {
	UID         string
	Direction   string // "credit" or "debit"
	Type        string
	Title       string
	Subtitle    string
	Amount      int64
	ReferenceID string
	Meta        map[string]string
}

// ApplyDiamondTx atomically credits or debits `walletBalance` and writes an immutable `diamond_ledger` entry.
func ApplyDiamondTx(ctx context.Context, input DiamondTxInput) (LedgerEntry, int64, error) {
	if input.Amount <= 0 {
		return LedgerEntry{}, 0, ErrInvalidAmount
	}
	if input.Direction != "credit" && input.Direction != "debit" {
		return LedgerEntry{}, 0, fmt.Errorf("invalid ledger direction")
	}

	userRef := config.FirestoreClient.Collection("users").Doc(input.UID)
	ledgerDocRef := userRef.Collection("diamond_ledger").NewDoc()

	var refDocRef *firestore.DocumentRef
	cleanRef := sanitizeRefID(input.ReferenceID)
	if cleanRef != "" {
		refDocRef = userRef.Collection("ledger_refs").Doc("dia_" + cleanRef)
	}

	var createdEntry LedgerEntry
	var finalWallet int64

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		if refDocRef != nil {
			refSnap, rErr := tx.Get(refDocRef)
			if rErr == nil && refSnap.Exists() {
				return ErrDuplicateReference
			}
			if rErr != nil && status.Code(rErr) != codes.NotFound {
				return rErr
			}
		}

		userSnap, err := tx.Get(userRef)
		if err != nil {
			return err
		}

		currentWallet := readInt64Field(userSnap.Data(), "walletBalance")
		var nextWallet int64

		if input.Direction == "debit" {
			if currentWallet < input.Amount {
				return ErrInsufficientDiamonds
			}
			nextWallet = currentWallet - input.Amount
		} else {
			nextWallet = currentWallet + input.Amount
		}

		now := time.Now().UTC()
		entry := LedgerEntry{
			ID:           ledgerDocRef.ID,
			Direction:    input.Direction,
			Type:         input.Type,
			Title:        input.Title,
			Subtitle:     input.Subtitle,
			Amount:       input.Amount,
			BalanceAfter: nextWallet,
			ReferenceID:  cleanRef,
			Meta:         input.Meta,
			CreatedAt:    now,
		}

		if err := tx.Set(ledgerDocRef, entry); err != nil {
			return err
		}

		if refDocRef != nil {
			if err := tx.Set(refDocRef, map[string]interface{}{
				"ledgerId":  ledgerDocRef.ID,
				"type":      input.Type,
				"createdAt": now,
			}); err != nil {
				return err
			}
		}

		if err := tx.Update(userRef, []firestore.Update{
			{Path: "walletBalance", Value: nextWallet},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		createdEntry = entry
		finalWallet = nextWallet
		return nil
	})

	if err != nil {
		return LedgerEntry{}, 0, err
	}

	return createdEntry, finalWallet, nil
}

// CreditGiftBeansTx atomically credits received gift beans to `earningsBalance` and logs to `bean_ledger`.
func CreditGiftBeansTx(
	ctx context.Context,
	receiverUID string,
	beansEarned int64,
	giftName string,
	senderUsername string,
	senderUserID string,
	referenceID string,
) (LedgerEntry, int64, error) {
	if beansEarned <= 0 {
		return LedgerEntry{}, 0, ErrInvalidAmount
	}

	userRef := config.FirestoreClient.Collection("users").Doc(receiverUID)
	beanLedgerRef := userRef.Collection("bean_ledger").NewDoc()

	var refDocRef *firestore.DocumentRef
	cleanRef := sanitizeRefID(referenceID)
	if cleanRef != "" {
		refDocRef = userRef.Collection("ledger_refs").Doc("bean_" + cleanRef)
	}

	var createdEntry LedgerEntry
	var finalBeans int64

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		if refDocRef != nil {
			refSnap, rErr := tx.Get(refDocRef)
			if rErr == nil && refSnap.Exists() {
				return ErrDuplicateReference
			}
			if rErr != nil && status.Code(rErr) != codes.NotFound {
				return rErr
			}
		}

		userSnap, err := tx.Get(userRef)
		if err != nil {
			return err
		}

		currentBeans := readInt64Field(userSnap.Data(), "earningsBalance")
		nextBeans := currentBeans + beansEarned
		now := time.Now().UTC()

		entry := LedgerEntry{
			ID:           beanLedgerRef.ID,
			Direction:    "credit",
			Type:         BeanTxGiftReceived,
			Title:        fmt.Sprintf("Gift Received: %s", giftName),
			Subtitle:     fmt.Sprintf("From %s (ID: %s)", senderUsername, senderUserID),
			Amount:       beansEarned,
			BalanceAfter: nextBeans,
			ReferenceID:  cleanRef,
			Meta: map[string]string{
				"giftName":       giftName,
				"senderUsername": senderUsername,
				"senderUserId":   senderUserID,
			},
			CreatedAt: now,
		}

		if err := tx.Set(beanLedgerRef, entry); err != nil {
			return err
		}

		if refDocRef != nil {
			if err := tx.Set(refDocRef, map[string]interface{}{
				"ledgerId":  beanLedgerRef.ID,
				"type":      BeanTxGiftReceived,
				"createdAt": now,
			}); err != nil {
				return err
			}
		}

		if err := tx.Update(userRef, []firestore.Update{
			{Path: "earningsBalance", Value: nextBeans},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		createdEntry = entry
		finalBeans = nextBeans
		return nil
	})

	if err != nil {
		return LedgerEntry{}, 0, err
	}

	return createdEntry, finalBeans, nil
}

// ExchangeBeansToDiamonds atomically deducts Beans from `earningsBalance`, adds Diamonds to `walletBalance`,
// and writes paired entries to both `bean_ledger` (debit) and `diamond_ledger` (credit).
func ExchangeBeansToDiamonds(
	ctx context.Context,
	uid string,
	packageID string,
	requestID string,
) (ExchangePackage, int64, int64, LedgerEntry, LedgerEntry, error) {
	pkg, ok := FindExchangePackage(packageID)
	if !ok {
		return ExchangePackage{}, 0, 0, LedgerEntry{}, LedgerEntry{}, ErrInvalidExchangePack
	}

	userRef := config.FirestoreClient.Collection("users").Doc(uid)
	beanLedgerRef := userRef.Collection("bean_ledger").NewDoc()
	diamondLedgerRef := userRef.Collection("diamond_ledger").NewDoc()

	var refDocRef *firestore.DocumentRef
	cleanRef := sanitizeRefID(requestID)
	if cleanRef != "" {
		refDocRef = userRef.Collection("ledger_refs").Doc("exch_" + cleanRef)
	}

	var newBeans int64
	var newDiamonds int64
	var beanEntry LedgerEntry
	var diamondEntry LedgerEntry

	err := config.FirestoreClient.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		if refDocRef != nil {
			refSnap, rErr := tx.Get(refDocRef)
			if rErr == nil && refSnap.Exists() {
				return ErrDuplicateReference
			}
			if rErr != nil && status.Code(rErr) != codes.NotFound {
				return rErr
			}
		}

		userSnap, err := tx.Get(userRef)
		if err != nil {
			return err
		}

		data := userSnap.Data()
		currentBeans := readInt64Field(data, "earningsBalance")
		currentDiamonds := readInt64Field(data, "walletBalance")

		if currentBeans < pkg.BeansCost {
			return ErrInsufficientBeans
		}

		nextBeans := currentBeans - pkg.BeansCost
		nextDiamonds := currentDiamonds + pkg.DiamondsCredited
		now := time.Now().UTC()

		meta := map[string]string{
			"packageId":        pkg.ID,
			"beansSpent":       fmt.Sprintf("%d", pkg.BeansCost),
			"diamondsCredited": fmt.Sprintf("%d", pkg.DiamondsCredited),
		}

		bEntry := LedgerEntry{
			ID:           beanLedgerRef.ID,
			Direction:    "debit",
			Type:         BeanTxBeansExchange,
			Title:        "Beans Exchange",
			Subtitle:     fmt.Sprintf("Converted to %s Diamonds", formatGroupedInt(pkg.DiamondsCredited)),
			Amount:       pkg.BeansCost,
			BalanceAfter: nextBeans,
			ReferenceID:  cleanRef,
			Meta:         meta,
			CreatedAt:    now,
		}

		dEntry := LedgerEntry{
			ID:           diamondLedgerRef.ID,
			Direction:    "credit",
			Type:         DiamondTxBeansExchange,
			Title:        "Beans Exchange Credit",
			Subtitle:     fmt.Sprintf("Exchanged %s Beans", formatGroupedInt(pkg.BeansCost)),
			Amount:       pkg.DiamondsCredited,
			BalanceAfter: nextDiamonds,
			ReferenceID:  cleanRef,
			Meta:         meta,
			CreatedAt:    now,
		}

		if err := tx.Set(beanLedgerRef, bEntry); err != nil {
			return err
		}
		if err := tx.Set(diamondLedgerRef, dEntry); err != nil {
			return err
		}

		if refDocRef != nil {
			if err := tx.Set(refDocRef, map[string]interface{}{
				"beanLedgerId":    beanLedgerRef.ID,
				"diamondLedgerId": diamondLedgerRef.ID,
				"packageId":       pkg.ID,
				"createdAt":       now,
			}); err != nil {
				return err
			}
		}

		if err := tx.Update(userRef, []firestore.Update{
			{Path: "earningsBalance", Value: nextBeans},
			{Path: "walletBalance", Value: nextDiamonds},
			{Path: "updatedAt", Value: now},
		}); err != nil {
			return err
		}

		newBeans = nextBeans
		newDiamonds = nextDiamonds
		beanEntry = bEntry
		diamondEntry = dEntry
		return nil
	})

	if err != nil {
		return ExchangePackage{}, 0, 0, LedgerEntry{}, LedgerEntry{}, err
	}

	return pkg, newBeans, newDiamonds, beanEntry, diamondEntry, nil
}

func sanitizeRefID(raw string) string {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.ReplaceAll(cleaned, "/", "_")
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	return cleaned
}

func readInt64Field(data map[string]interface{}, key string) int64 {
	if data == nil {
		return 0
	}
	raw, ok := data[key]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}

func formatGroupedInt(n int64) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte(',')
		}
	}
	return b.String()
}

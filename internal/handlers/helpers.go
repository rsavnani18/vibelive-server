package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"

	"firebase.google.com/go/v4/db"
	"github.com/rsavnani18/vibelive-server/internal/config"
)

const suspendedSupportMessage = "Your account is suspended by admin. Please contact our email support: codevix26@gmail.com"

type rtdbRateState struct {
	Count       int   `json:"count"`
	WindowStart int64 `json:"windowStart"`
}

func safeRTDBRateKey(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "empty"
	}
	if len(cleaned) <= 64 && !strings.ContainsAny(cleaned, ".#$[]/ \t\r\n") {
		return cleaned
	}
	sum := sha256.Sum256([]byte(cleaned))
	return hex.EncodeToString(sum[:16])
}

// allowDistributedRateLimit enforces a serverless-safe fixed-window limit in RTDB across all Vercel instances.
func allowDistributedRateLimit(
	ctx context.Context,
	bucket string,
	key string,
	limit int,
	window time.Duration,
	now time.Time,
	fallbackMap map[string]ipRateEntry,
) bool {
	if strings.TrimSpace(key) == "" || limit <= 0 {
		return true
	}

	if config.RealtimeDBClient == nil {
		return allowRateEntry(fallbackMap, key, limit, now)
	}

	txCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()

	nowMs := now.UnixMilli()
	windowMs := window.Milliseconds()
	ref := config.RealtimeDBClient.NewRef("rate_limits/" + safeRTDBRateKey(bucket) + "/" + safeRTDBRateKey(key))

	allowed := true
	err := ref.Transaction(txCtx, func(tn db.TransactionNode) (interface{}, error) {
		var st rtdbRateState
		_ = tn.Unmarshal(&st)

		if st.WindowStart <= 0 || nowMs-st.WindowStart >= windowMs {
			allowed = true
			return rtdbRateState{
				Count:       1,
				WindowStart: nowMs,
			}, nil
		}

		if st.Count >= limit {
			allowed = false
			return st, nil
		}

		st.Count++
		allowed = true
		return st, nil
	})
	if err != nil {
		return allowRateEntry(fallbackMap, key, limit, now)
	}

	return allowed
}

// sanitizeDisplayText strips invisible Unicode directional spoofing & control characters
func sanitizeDisplayText(input string) string {
	trimmed := strings.TrimSpace(input)
	return strings.Map(func(r rune) rune {
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		if unicode.IsControl(r) && r != '\n' {
			return -1
		}
		return r
	}, trimmed)
}

func formatRemainingDuration(d time.Duration) string {
	if d <= 0 {
		return "a few seconds"
	}
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60

	if hours > 0 {
		if minutes > 0 {
			return fmt.Sprintf("%dh %dm", hours, minutes)
		}
		return fmt.Sprintf("%d hour(s)", hours)
	}
	if minutes > 0 {
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%d second(s)", seconds)
}

func formatRaceNumber(n int64) string {
	if n < 0 {
		return "-" + formatRaceNumber(-n)
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	last3 := s[len(s)-3:]
	rest := s[:len(s)-3]
	var parts []string
	for len(rest) > 2 {
		parts = append([]string{rest[len(rest)-2:]}, parts...)
		rest = rest[:len(rest)-2]
	}
	if rest != "" {
		parts = append([]string{rest}, parts...)
	}
	return strings.Join(parts, ",") + "," + last3
}

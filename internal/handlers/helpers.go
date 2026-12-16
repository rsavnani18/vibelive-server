package handlers

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

const suspendedSupportMessage = "Your account is suspended by admin. Please contact our email support: codevix26@gmail.com"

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

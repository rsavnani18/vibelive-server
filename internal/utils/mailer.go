package utils

import (
	"fmt"
	"net/smtp"
	"os"
	"strings"
)

// SendMPINOTP sends a 6-digit security code using personal Gmail SMTP
func SendMPINOTP(toEmail, username, otpCode string) error {
	fromEmail := strings.TrimSpace(os.Getenv("SMTP_EMAIL"))
	appPassword := strings.ReplaceAll(strings.TrimSpace(os.Getenv("SMTP_APP_PASSWORD")), " ", "")

	if fromEmail == "" || appPassword == "" {
		return fmt.Errorf("email service is not configured on the server")
	}

	displayName := strings.TrimSpace(username)
	if displayName == "" {
		displayName = "VibeLive User"
	}

	subject := "VibeLive Security Code for MPIN Setup"
	body := fmt.Sprintf(
		"Hi %s,\r\n\r\n"+
			"Your VibeLive verification code to set or update your 6-digit MPIN is:\r\n\r\n"+
			"    %s\r\n\r\n"+
			"This code will expire in 5 minutes. Do not share this code with anyone.\r\n"+
			"If you did not request this change, you can safely ignore this email.\r\n\r\n"+
			"— VibeLive Security Team",
		displayName,
		otpCode,
	)

	msg := strings.Join([]string{
		fmt.Sprintf("From: VibeLive Security <%s>", fromEmail),
		fmt.Sprintf("To: %s", toEmail),
		fmt.Sprintf("Subject: %s", subject),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=\"UTF-8\"",
		"",
		body,
	}, "\r\n")

	auth := smtp.PlainAuth("", fromEmail, appPassword, "smtp.gmail.com")
	return smtp.SendMail("smtp.gmail.com:587", auth, fromEmail, []string{toEmail}, []byte(msg))
}

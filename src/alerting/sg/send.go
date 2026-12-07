package sg

import (
	"context"
	"fmt"

	"github.com/sendgrid/sendgrid-go/helpers/mail"
)

// SendMail sends an email to the configured mailing list.
func SendMail(ctx context.Context, subject string, body string) error {
	if gSendGridClient == nil {
		return nil
	}

	message := mail.NewV3Mail()
	message.SetFrom(gSenderEmail)
	message.Subject = subject

	content := mail.NewContent("text/plain", body)
	message.AddContent(content)

	personalization := mail.NewPersonalization()
	personalization.AddTos(gMailingList...)

	message.AddPersonalizations(personalization)

	// SendWithContext mutates its client's request body, so use a per-call copy.
	client := *gSendGridClient
	response, err := client.SendWithContext(ctx, message)
	if err != nil {
		return fmt.Errorf("send SendGrid alert: %w", err)
	}
	if response == nil {
		return fmt.Errorf("send SendGrid alert: empty response")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("SendGrid alert returned HTTP status %d", response.StatusCode)
	}

	return nil
}

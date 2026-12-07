package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/hashicorp/go-retryablehttp"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
)

// PublishEmbed publishes an embed to the configured webhook. If color is 0,
// it defaults to 0x3498db.
func PublishEmbed(ctx context.Context, title, description string, color int) error {
	if gDiscordHttpClient == nil {
		return nil
	}

	if color == 0 {
		color = 0x3498db
	}

	data := &postData{
		Embeds: []*embed{
			{
				Title:       title,
				Description: description,
				Color:       color,
			},
		},
	}

	if *flags.DiscordAlertRoleId > 0 {
		data.Content = fmt.Sprintf("<@&%d>", *flags.DiscordAlertRoleId)
		data.AllowedMentions = new(allowedMentions)
		data.AllowedMentions.Roles = []uint64{*flags.DiscordAlertRoleId}
	}

	marshalledData, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal Discord alert: %w", err)
	}

	request, err := retryablehttp.NewRequestWithContext(ctx, "POST", *flags.DiscordWebHookUri, bytes.NewBuffer(marshalledData))
	if err != nil {
		return fmt.Errorf("create Discord alert request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json; charset=UTF-8")

	response, err := gDiscordHttpClient.Do(request)
	if err != nil {
		return fmt.Errorf("send Discord alert: %s", redactWebhookURL(err.Error()))
	}
	defer response.Body.Close()

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		if readErr != nil {
			return errors.Join(
				fmt.Errorf("Discord alert returned HTTP status %d", response.StatusCode),
				fmt.Errorf("read Discord error response: %w", readErr),
			)
		}
		return fmt.Errorf("Discord alert returned HTTP status %d: %s", response.StatusCode, redactWebhookURL(string(responseBody)))
	}

	return nil
}

func redactWebhookURL(value string) string {
	webhookURL := *flags.DiscordWebHookUri
	if webhookURL == "" {
		return value
	}

	return strings.ReplaceAll(value, webhookURL, "[redacted]")
}

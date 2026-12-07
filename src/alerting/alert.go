package alerting

import (
	"context"
	"errors"
	"fmt"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/alerting/discord"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/alerting/sg"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/alerting/sns"
)

// Alert sends a notification through all configured alerting methods.
func Alert(ctx context.Context, title, description string) error {
	if !gAlertingEnabled {
		return nil
	}

	return errors.Join(
		sns.PublishToSnsTopic(ctx, fmt.Sprintf("%s\n\n%s", title, description)),
		sg.SendMail(ctx, title, description),
		discord.PublishEmbed(ctx, title, description, 0x0),
	)
}

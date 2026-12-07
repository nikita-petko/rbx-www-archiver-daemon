package sns

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
)

// PublishToSnsTopic publishes a message to the configured SNS topic.
func PublishToSnsTopic(ctx context.Context, body string) error {
	if gSnsClient == nil {
		return nil
	}

	_, err := gSnsClient.Publish(ctx, &sns.PublishInput{
		TopicArn: flags.SnsTopicArn,
		Message:  &body,
	})

	if err != nil {
		return fmt.Errorf("publish SNS alert: %w", err)
	}

	return nil
}

package messaging_test

import (
	"context"
	"fmt"

	"github.com/karma-git/appkit-go/appkit/messaging"
)

// A synchronous in-memory sink for a single producer.
type logSink []messaging.Message

func (s *logSink) Publish(ctx context.Context, m messaging.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	*s = append(*s, m)
	return nil
}

func ExamplePublisher() {
	var sink logSink
	var pub messaging.Publisher = &sink
	event := messaging.Message{MessageID: "event-7", Topic: "orders", PartitionKey: "cart-1"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fmt.Println(pub.Publish(ctx, event), len(sink))
	// Retry the same logical event with the same identity.
	if err := pub.Publish(context.Background(), event); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(sink[0].MessageID, len(sink))
	// Output:
	// context canceled 0
	// event-7 1
}

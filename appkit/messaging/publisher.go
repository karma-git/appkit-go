// Package messaging defines the publication contract shared by producers and relays.
package messaging

import "context"

// Message identifies one logical event. Keep MessageID stable across retries
// and replay. PartitionKey is optional. Treat Headers and Payload as read-only.
type Message struct {
	MessageID, Topic, PartitionKey string
	Payload                        []byte
	Headers                        map[string]string
}

// Publisher publishes a single message synchronously. Publish must honor
// cancellation and return nil only after confirmation. A failed or uncertain
// outcome returns an error and may result in duplicate delivery on retry.
type Publisher interface {
	Publish(context.Context, Message) error
}

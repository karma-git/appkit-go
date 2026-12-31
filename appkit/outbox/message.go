// Package outbox delivers events committed alongside domain writes in PostgreSQL.
package outbox

import (
	"context"
	"errors"
	"maps"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/protobuf/proto"
)

type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// Message is the event persisted by Insert and handed to the publisher.
type Message = messaging.Message

type insertOptions struct{ table string }
type InsertOption func(*insertOptions)

func WithTable(name string) InsertOption { return func(o *insertOptions) { o.table = name } }

const defaultTable = "appkit_outbox"

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

func tableName(opts []InsertOption) (string, error) {
	o := insertOptions{defaultTable}
	for _, opt := range opts {
		opt(&o)
	}
	if !identifier.MatchString(o.table) {
		return "", errors.New("invalid OUTBOX_TABLE")
	}
	return `"` + o.table + `"`, nil
}

// Insert should receive the domain transaction, not a separate pool connection.
func Insert(ctx context.Context, tx Execer, m Message, opts ...InsertOption) error {
	table, err := tableName(opts)
	if err != nil {
		return err
	}
	if m.Topic == "" {
		return errors.New("outbox: missing topic")
	}
	if m.MessageID == "" {
		m.MessageID = uuid.NewString()
	}
	headers := maps.Clone(m.Headers)
	if headers == nil {
		headers = map[string]string{}
	}
	delete(headers, "watermill_uuid")
	delete(headers, "kafka_partition_key")
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(headers))
	if m.Payload == nil {
		m.Payload = []byte{}
	}
	// Allocate the sequence only after the previous writer for this key
	// commits or rolls back. Otherwise a higher id could be claimed while
	// its predecessor is still invisible. The relay never takes this lock.
	_, err = tx.Exec(ctx, `INSERT INTO `+table+` (message_id,topic,partition_key,payload,headers)
		SELECT $1,$2,$3,$4,$5 FROM pg_advisory_xact_lock(hashtextextended($3,hashtextextended($6,1)))`,
		m.MessageID, m.Topic, m.PartitionKey, m.Payload, headers, table)
	return err
}

func InsertProto(ctx context.Context, tx Execer, topic, key string, event proto.Message, opts ...InsertOption) error {
	if event == nil {
		return errors.New("outbox: missing event")
	}
	payload, err := proto.Marshal(event)
	if err != nil {
		return err
	}
	return Insert(ctx, tx, Message{Topic: topic, PartitionKey: key, Payload: payload, Headers: map[string]string{"proto_type": string(event.ProtoReflect().Descriptor().FullName())}}, opts...)
}

// Replay requeues exactly one parked event without changing its identity.
func Replay(ctx context.Context, db Execer, id string, opts ...InsertOption) (bool, error) {
	table, err := tableName(opts)
	if err != nil {
		return false, err
	}
	tag, err := db.Exec(ctx, `UPDATE `+table+` SET attempts=0,next_attempt_at=now(),dead_at=NULL WHERE message_id=$1 AND dead_at IS NOT NULL AND published_at IS NULL`, id)
	return tag.RowsAffected() == 1, err
}

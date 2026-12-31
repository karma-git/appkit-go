package outbox

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

type relayMetrics struct {
	published, failed, parked metric.Int64Counter
	pending, dead             metric.Int64Gauge
	pendingAge, deadAge       metric.Float64Gauge
}

func newMetrics(mp metric.MeterProvider) relayMetrics {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	m := mp.Meter("appkit/outbox")
	var r relayMetrics
	r.published, _ = m.Int64Counter("appkit_outbox_published")
	r.failed, _ = m.Int64Counter("appkit_outbox_publish_errors")
	r.parked, _ = m.Int64Counter("appkit_outbox_dead")
	r.pending, _ = m.Int64Gauge("appkit_outbox_pending_messages")
	r.dead, _ = m.Int64Gauge("appkit_outbox_dead_messages")
	r.pendingAge, _ = m.Float64Gauge("appkit_outbox_oldest_pending_age_seconds")
	r.deadAge, _ = m.Float64Gauge("appkit_outbox_oldest_dead_age_seconds")
	return r
}

func (r *Relay) sample(ctx context.Context, db relayDB) error {
	var pending, dead int64
	var pendingAge, deadAge float64
	err := db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE dead_at IS NULL),count(dead_at),
		coalesce(extract(epoch FROM now()-min(created_at) FILTER (WHERE dead_at IS NULL)),0),
		coalesce(extract(epoch FROM now()-min(dead_at)),0)
		FROM `+r.table+` WHERE published_at IS NULL`).Scan(&pending, &dead, &pendingAge, &deadAge)
	if err == nil {
		r.metrics.pending.Record(ctx, pending)
		r.metrics.dead.Record(ctx, dead)
		r.metrics.pendingAge.Record(ctx, pendingAge)
		r.metrics.deadAge.Record(ctx, deadAge)
	}
	return err
}

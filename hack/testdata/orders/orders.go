// Package orders demonstrates service wiring from outside the AppKit module.
package orders

import (
	"io"
	"net/http"
	"time"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/httpserver"
	"github.com/karma-git/appkit-go/appkit/kafka"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/karma-git/appkit-go/appkit/obs"
	"github.com/karma-git/appkit-go/appkit/outbox"
	"github.com/karma-git/appkit-go/appkit/postgres"
)

func newApp(base config.Base, telemetry appkit.Component, stdout io.Writer) *appkit.App {
	return appkit.New(appkit.Options{
		Name:                 base.ServiceName,
		ShutdownTimeout:      base.ShutdownTimeout,
		ShutdownDelay:        base.ShutdownDelay,
		Telemetry:            telemetry,
		TelemetryTimeout:     2 * time.Second,
		ReadinessConcurrency: 2,
		ReadinessTimeout:     time.Second,
		Stdout:               stdout,
	})
}

type listeners struct {
	admin            *obs.AdminServer
	public, internal *httpserver.Server
}

func registerHTTP(app *appkit.App, base config.Base, store appkit.Component, list, callback http.Handler) (listeners, error) {
	admin := obs.NewAdminServer(obs.AdminConfig{
		Addr: base.AdminAddr, Readiness: app.CheckReadiness,
	})
	public := http.NewServeMux()
	public.Handle("GET /orders", list)
	internal := http.NewServeMux()
	internal.Handle("POST /callback", callback)
	api, err := httpserver.NewServer(httpserver.ServerConfig{
		Name: "public", Addr: base.HTTPAddr, Handler: public,
	})
	if err != nil {
		return listeners{}, err
	}
	hooks, err := httpserver.NewServer(httpserver.ServerConfig{
		Name: "internal", Addr: base.HTTPInternalAddr, Handler: internal,
	})
	if err != nil {
		return listeners{}, err
	}
	app.Register(admin, store, hooks, api)
	return listeners{admin, api, hooks}, nil
}

func registerWorker(app *appkit.App, sub kafka.Subscriber, pub messaging.Publisher, apply kafka.Handler) error {
	worker, err := kafka.NewWorker(kafka.WorkerConfig{
		PoisonQueueTopic: "orders.dlq", PoisonQueuePublisher: pub,
	})
	if err != nil {
		return err
	}
	if err := worker.AddConsumerHandler("apply", "orders", sub, apply); err != nil {
		return err
	}
	app.Register(worker)
	return nil
}

func registerRelay(app *appkit.App, db *postgres.Client, pub messaging.Publisher, cfg outbox.RelayConfig) error {
	relay, err := outbox.NewDeferredRelay(db.Pool, pub, cfg)
	if err != nil {
		return err
	}
	app.Register(db, relay)
	return nil
}

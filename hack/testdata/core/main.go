package main

import (
	"context"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/config"
)

type component struct {
	cancel  context.CancelFunc
	stopped bool
}

func (*component) Name() string                  { return "core" }
func (*component) Ready(context.Context) error   { return nil }
func (c *component) Start(context.Context) error { c.cancel(); return nil }
func (c *component) Stop(context.Context) error  { c.stopped = true; return nil }

func main() {
	loader := config.NewLoader()
	base := config.LoadBase(loader, "minimal-consumer")
	if err := loader.Err(); err != nil {
		panic(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &component{cancel: cancel}
	app := appkit.New(appkit.Options{Name: base.ServiceName})
	app.Register(c)
	if err := app.Run(ctx); err != nil {
		panic(err)
	}
	if !c.stopped {
		panic("registered component was not stopped")
	}
}

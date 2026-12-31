package main

import (
	"context"
	"net/http"
	"time"

	"github.com/karma-git/appkit-go/appkit/httpserver"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv, err := httpserver.NewServer(httpserver.ServerConfig{
		Addr:    "127.0.0.1:0",
		Handler: mux,
	})
	if err != nil {
		panic(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		panic(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := srv.Stop(ctx); err != nil {
			panic(err)
		}
	}()
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://" + srv.Addr() + "/ping")
	if err != nil {
		panic(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		panic(res.Status)
	}
}

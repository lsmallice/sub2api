// Command supplier-adapter exposes the supplier-v1 contract to the sub2api
// main site on top of account vendors that speak a slightly different dialect.
//
// It is a translation layer only: it never stores an order, never invents a
// result and never retries a submission. Idempotency is forwarded verbatim so
// the vendor remains the single source of truth for that key.
package main

import (
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatalf("supplier-adapter: %v", err)
	}
	handler := newHandler(cfg)
	errs := make(chan error, len(cfg.Listens))
	for _, addr := range cfg.Listens {
		server := &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       90 * time.Second,
		}
		log.Printf("supplier-adapter listening on %s vendors=%v", addr, cfg.VendorNames())
		go func(addr string, server *http.Server) {
			if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				errs <- err
			}
		}(addr, server)
	}
	log.Fatalf("supplier-adapter: %v", <-errs)
}

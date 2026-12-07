package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kayabetul744/icerik-deposu-couchbase/internal/httpapi"
	"github.com/kayabetul744/icerik-deposu-couchbase/internal/store"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	s, err := store.Open(ctx, os.Getenv("COUCHBASE_URL"), os.Getenv("COUCHBASE_USER"), os.Getenv("COUCHBASE_PASSWORD"), os.Getenv("COUCHBASE_BUCKET"))
	if err != nil {
		log.Error("Couchbase bağlantısı kurulamadı", "hata", err)
		os.Exit(1)
	}
	defer s.Cluster.Close(nil)

	srv := &http.Server{
		Addr: ":8081", Handler: httpapi.New(s, log),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("servis hazır", "adres", srv.Addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Error("servis durdu", "hata", err)
		os.Exit(1)
	}
}

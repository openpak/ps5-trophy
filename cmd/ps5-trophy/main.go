// Command ps5-trophy serves the trophy slice of m.np.playstation.com.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/openpak/ps5-common/accountcore"
	"github.com/openpak/ps5-common/oauth"
	"openpak/ps5-trophy/internal/api"
	"openpak/ps5-trophy/internal/config"
	"openpak/ps5-trophy/internal/store"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	signer, err := oauth.NewSigner([]byte(cfg.TokenKey))
	if err != nil {
		log.Error("token key", "err", err)
		os.Exit(2)
	}
	var st store.Store
	var sets interface{ AddSet(store.Set) error }
	if cfg.DevMemory {
		log.Warn("PS5_DEV_MEMORY=1: earned trophies are kept in memory and lost on restart (development only)")
		m := store.NewMemory()
		st, sets = m, m
	} else {
		ach, conn, err := store.DialAchievements(cfg.AchievementsAddr, cfg.AchievementsKey, log)
		if err != nil {
			log.Error("achievements", "err", err)
			os.Exit(2)
		}
		defer conn.Close()
		st, sets = ach, ach
		log.Info("earned trophies stored in the achievements core", "addr", cfg.AchievementsAddr)
	}
	var core accountcore.Core
	if cfg.CoreURL != "" {
		c, err := accountcore.New(cfg.CoreURL, cfg.CoreToken, nil)
		if err != nil {
			log.Error("account core", "err", err)
			os.Exit(2)
		}
		core = c
	}
	if cfg.SetsDir != "" {
		n, err := store.LoadDir(sets, cfg.SetsDir)
		if err != nil {
			log.Error("load trophy sets", "err", err)
			os.Exit(2)
		}
		log.Info("trophy sets loaded", "files", n)
	}
	a := &api.Server{St: st, Core: core, Verifier: signer, InternalKey: cfg.InternalKey, Log: log}
	srv := &http.Server{Addr: cfg.Addr, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Info("ps5-trophy listening", "addr", cfg.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

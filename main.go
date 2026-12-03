package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

type app struct {
	ctx        context.Context
	db         *sql.DB
	admin      [sha256.Size]byte
	password   [sha256.Size]byte
	sessionsMu sync.Mutex
	sessions   map[string]time.Time
	running    sync.Map
	batchMu    sync.Mutex
	loginLimit loginLimiter
	public     *publicConfig
	secrets    *secretCodec
	client     *http.Client
	chromePath string
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func run() error {
	password := os.Getenv("CHECKIN_ADMIN_PASSWORD")
	if path := os.Getenv("CHECKIN_ADMIN_PASSWORD_FILE"); path != "" {
		value, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("无法读取 CHECKIN_ADMIN_PASSWORD_FILE")
		}
		password = strings.TrimRight(string(value), "\r\n")
	}
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("请设置 CHECKIN_ADMIN_PASSWORD_FILE 或 CHECKIN_ADMIN_PASSWORD")
	}
	listen := envOr("CHECKIN_ADDR", "127.0.0.1:8080")
	initialProxy := os.Getenv("CHECKIN_PROXY_URL")
	public, err := loadPublicConfig(strings.TrimSpace(os.Getenv("CHECKIN_PUBLIC_ORIGIN")), listen, initialProxy)
	if err != nil {
		return err
	}
	if public == nil && os.Getenv("CHECKIN_REQUIRE_PUBLIC") == "1" {
		return fmt.Errorf("CHECKIN_REQUIRE_PUBLIC 已启用，需要配置 CHECKIN_PUBLIC_ORIGIN")
	}
	secrets, err := loadSecretCodec(os.Getenv("CHECKIN_DATA_KEY_FILE"))
	if err != nil {
		return err
	}
	if public != nil && (len(password) < 16 || secrets == nil) {
		return fmt.Errorf("公网模式需要至少 16 字节的管理员密码和 CHECKIN_DATA_KEY_FILE")
	}
	db, err := openStore(envOr("CHECKIN_DB", "checkin.sqlite3"), initialProxy)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := prepareSecrets(db, secrets); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &app{
		ctx: ctx, db: db,
		admin:      sha256.Sum256([]byte(envOr("CHECKIN_ADMIN_USER", "admin"))),
		password:   sha256.Sum256([]byte(password)),
		sessions:   make(map[string]time.Time),
		chromePath: strings.TrimSpace(os.Getenv("CHECKIN_CHROME_PATH")),
		client:     newCheckinClient(nil),
		public:     public,
		secrets:    secrets,
	}
	srv := &http.Server{
		Addr:              listen,
		Handler:           a.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		a.runScheduler()
	}()
	serverErr := make(chan error, 1)
	go func() {
		log.Printf("签到面板监听 %s", listener.Addr())
		serverErr <- srv.Serve(listener)
	}()
	select {
	case err = <-serverErr:
		stop()
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = srv.Shutdown(shutdownCtx)
	}
	<-schedulerDone
	return err
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

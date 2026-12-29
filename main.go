package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/tolatolatop/devport/internal/engine"
	"github.com/tolatolatop/devport/internal/slave"
)

type region struct {
	Host    string `json:"host"`
	CertDir string `json:"cert_dir"`
}

func newApp(ctx context.Context, c config, dsn string, regions map[string]region) *App {
	check(os.MkdirAll(c.Dir, 0700))
	if c.Mode == "" || c.Mode == "all" {
		c.Mode = "standalone"
	}
	switch c.Mode {
	case "standalone", "master", "api", "proxy", "worker":
	default:
		panic("mode must be standalone, master, slave, all, api, proxy or worker")
	}
	if c.Mode == "proxy" || c.Mode == "api" {
		c.Workers = 0
	}
	if (c.Mode == "standalone" || c.Mode == "master" || c.Mode == "worker") && c.Workers < 1 || c.Workers > 64 || c.SessionHours < 1 || c.SessionHours > 24*30 {
		panic("invalid worker count or session duration")
	}
	if c.AppHost == "" {
		c.AppHost = "localhost"
		if p := c.URL.Port(); p != "" {
			c.AppHost += ":" + p
		}
	}
	c.AppHost = strings.ToLower(c.AppHost)
	if strings.ContainsAny(c.AppHost, "/@?# *") || strings.HasSuffix(c.URL.Host, "."+c.AppHost) {
		panic("use separate control and application hosts")
	}
	if c.SCIM != "" && len(c.SCIM) < 32 || c.Metrics != "" && len(c.Metrics) < 32 {
		panic("service tokens must be at least 32 characters")
	}
	s := openStore(c.Dir, dsn)
	a := &App{Store: s, cfg: c, ctx: ctx, ready: make(chan struct{}, c.Workers), engines: map[string]*engine.Engine{}, hashes: make(chan struct{}, 4), failures: map[string][]time.Time{}}
	if c.Mode == "master" {
		a.fleet = newFleet()
		regions = nil
	}
	for name, r := range regions {
		if !slug.MatchString(name) {
			panic("invalid region")
		}
		e, err := engine.New(s.Instance, r.Host, r.CertDir)
		check(err)
		a.engines[name] = e
	}
	if a.fleet == nil && a.engines["local"] == nil {
		panic("a local region is required")
	}
	if c.Mode == "worker" {
		return a
	}
	if c.Mode != "proxy" {
		a.initSSO(ctx)
		a.initGit()
		a.sshKey = hostKey(c.Dir)
		s.bootstrap(c.Dir)
	}
	a.routes()
	return a
}
func (a *App) close() {
	if a.fleet != nil {
		a.fleet.close()
	}
	a.gateways.Range(func(key, value any) bool { a.drop(key.(string)); return true })
	a.db.Close()
}
func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var c config
	fs.StringVar(&c.Mode, "mode", env("DP_MODE", "standalone"), "standalone | master | slave | all | api | worker | proxy")
	fs.StringVar(&c.Dir, "data", env("DP_DATA", "data"), "private data directory")
	fs.StringVar(&c.Listen, "listen", env("DP_LISTEN", "127.0.0.1:3170"), "HTTP listen address")
	web := fs.String("url", os.Getenv("DP_URL"), "public origin")
	fs.StringVar(&c.AppHost, "app-host", os.Getenv("DP_APP_HOST"), "application DNS suffix with optional port")
	fs.StringVar(&c.TLSCert, "cert", os.Getenv("DP_TLS_CERT"), "TLS certificate")
	fs.StringVar(&c.TLSKey, "key", os.Getenv("DP_TLS_KEY"), "TLS private key")
	fs.IntVar(&c.Workers, "workers", 3, "number of concurrent builds")
	fs.IntVar(&c.SessionHours, "session-hours", 12, "session lifetime")
	slaveFile := fs.String("slave-config", env("DP_SLAVE_CONFIG", slave.DefaultConfig), "private JSON file for slave mode")
	fs.Parse(args)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if c.Mode == "slave" {
		cfg, err := slave.Load(*slaveFile)
		check(err)
		check(slave.Run(ctx, cfg, false))
		return
	}
	if *web == "" {
		host, _, err := net.SplitHostPort(c.Listen)
		check(err)
		if host != "localhost" && !net.ParseIP(host).IsLoopback() {
			panic("set DP_URL explicitly for a public listener")
		}
		scheme := "http"
		if c.TLSCert != "" {
			scheme = "https"
		}
		*web = scheme + "://" + c.Listen
	}
	c.URL = parseURL(*web)
	if (c.TLSCert == "") != (c.TLSKey == "") {
		panic("both TLS certificate and key are required")
	}
	var err error
	c.Dir, err = filepath.Abs(c.Dir)
	check(err)
	c.Node = env("DP_NODE", c.Mode+"-"+random(4))
	c.SCIM = os.Getenv("DP_SCIM_TOKEN")
	c.Metrics = os.Getenv("DP_METRICS_TOKEN")
	regions := map[string]region{"local": {Host: env("DP_DOCKER_HOST", "unix:///var/run/docker.sock"), CertDir: os.Getenv("DP_DOCKER_CERTS")}}
	if raw := os.Getenv("DP_REGIONS"); c.Mode != "master" && raw != "" {
		check(json.Unmarshal([]byte(raw), &regions))
	}
	a := newApp(ctx, c, os.Getenv("DP_DATABASE_URL"), regions)
	defer a.close()
	check(a.serve(ctx))
}
func main() {
	defer func() {
		if x := recover(); x != nil {
			log.Print(x)
			os.Exit(1)
		}
	}()
	if len(os.Args) == 1 {
		serve(nil)
		return
	}
	if os.Args[1] == "serve" {
		serve(os.Args[2:])
		return
	}
	if err := cli(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

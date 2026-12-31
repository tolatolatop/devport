package slave

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/coder/websocket"
	"github.com/tolatolatop/devport/internal/engine"
)

const DefaultConfig = "/opt/devport-slave/config.json"
const DefaultSocket = "/var/run/docker.sock"

// Config belongs exclusively to this VM. It contains no SSH or user credentials.
type Config struct {
	Master       string `json:"master"`
	Instance     string `json:"instance"`
	Name         string `json:"name"`
	Token        string `json:"token"`
	DockerSocket string `json:"docker_socket,omitempty"`
}

var nameRE = regexp.MustCompile("^[a-z][a-z0-9-]{0,39}$")
var instanceRE = regexp.MustCompile("^[a-f0-9]{16}$")
var tokenRE = regexp.MustCompile("^[a-f0-9]{64}$")

func ValidName(name string) bool {
	return nameRE.MatchString(name) && name != "local" && name != "auto"
}

func SecureOrigin(u *url.URL) bool {
	return u != nil && (u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))
}

func (c Config) Validate() error {
	u, err := url.Parse(c.Master)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || !SecureOrigin(u) {
		return errors.New("slave 需要 HTTPS master 地址，本机回环可使用 HTTP")
	}
	if !ValidName(c.Name) || !instanceRE.MatchString(c.Instance) || !tokenRE.MatchString(c.Token) {
		return errors.New("slave 配置缺少有效的名称、部署标识或凭据")
	}
	if c.DockerSocket != "" && (c.DockerSocket == "/" || !filepath.IsAbs(c.DockerSocket) || filepath.Clean(c.DockerSocket) != c.DockerSocket) {
		return errors.New("Docker 套接字必须为本机绝对路径")
	}
	return nil
}

func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 16384 {
		return Config{}, errors.New("请使用仅所有者可读的 slave 配置文件（0600）")
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var cfg Config
	if dec.Decode(&cfg) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return Config{}, errors.New("slave 配置文件格式错误")
	}
	return cfg, cfg.Validate()
}

func (c Config) endpoint(op string) string {
	return c.Master + "/api/slaves/" + c.Name + "/" + op
}
func (c Config) headers() http.Header {
	h := make(http.Header)
	h.Set("Authorization", "Bearer "+c.Token)
	h.Set("X-DevPort-Instance", c.Instance)
	return h
}

//go:embed master-ca.pem
var masterCA []byte

type masterClient struct {
	*http.Client
}

func newMasterClient(bundle []byte) (*masterClient, error) {
	client := &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if len(bundle) != 0 {
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("读取系统证书失败: %w", err)
		}
		if !roots.AppendCertsFromPEM(bundle) {
			return nil, errors.New("内嵌 master 证书无效")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		client.Transport = transport
	}
	return &masterClient{client}, nil
}

var (
	ErrDockerCheck  = errors.New("无法访问本机 Docker")
	ErrMasterCheck  = errors.New("无法连接 master，请检查地址、网络和证书")
	ErrUpgradeCheck = errors.New("master WebSocket 握手失败")
)

// Run verifies the local socket and the master's identity endpoint when check
// is set. The service itself survives both Docker and network outages.
func Run(ctx context.Context, c Config, check bool) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.DockerSocket == "" {
		c.DockerSocket = DefaultSocket
	}
	e, err := engine.New(c.Instance, "unix://"+c.DockerSocket, "")
	if err != nil {
		return err
	}
	client, err := newMasterClient(masterCA)
	if err != nil {
		return err
	}
	if check {
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if e.Ping(probe) != nil {
			return ErrDockerCheck
		}
		r, err := http.NewRequestWithContext(ctx, "GET", c.endpoint("verify"), nil)
		if err != nil {
			return err
		}
		r.Header = c.headers()
		res, err := client.Do(r)
		if err != nil {
			return ErrMasterCheck
		}
		res.Body.Close()
		if res.StatusCode != 204 {
			return fmt.Errorf("%w (HTTP %d)", ErrMasterCheck, res.StatusCode)
		}
		// Verify the actual Upgrade route as well, without displacing a live
		// agent during a rolling update.
		ws, err := client.dial(ctx, c, true)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUpgradeCheck, err)
		}
		return ws.CloseNow()
	}
	return client.run(ctx, c, e)
}

func (client *masterClient) run(ctx context.Context, c Config, e engine.Runtime) error {
	retry := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := client.connect(ctx, c, e)
		if ctx.Err() != nil {
			break
		}
		if time.Since(start) > 30*time.Second {
			retry = time.Second
		}
		delay := retry/2 + rand.N(retry/2)
		log.Printf("slave %s · %v · %s 后重连", c.Name, err, delay.Round(time.Millisecond))
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		retry = min(retry*2, 30*time.Second)
	}
	return nil
}

func (client *masterClient) dial(ctx context.Context, c Config, probe bool) (*websocket.Conn, error) {
	h := c.headers()
	if probe {
		h.Set("X-DevPort-Probe", "1")
	}
	ws, res, err := websocket.Dial(ctx, c.endpoint("connect"), &websocket.DialOptions{
		HTTPClient: client.Client, HTTPHeader: h, Subprotocols: []string{Protocol},
	})
	if err != nil {
		if res != nil {
			return nil, fmt.Errorf("master 拒绝连接 (HTTP %d)", res.StatusCode)
		}
		return nil, errors.New("master 连接失败，请检查地址、网络和证书")
	}
	if ws.Subprotocol() != Protocol {
		ws.CloseNow()
		return nil, errors.New("master 协议不兼容")
	}
	return ws, nil
}

func (client *masterClient) connect(ctx context.Context, c Config, e engine.Runtime) error {
	ws, err := client.dial(ctx, c, false)
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	log.Printf("slave %s · 已连接 master", c.Name)
	_ = serve(ctx, ws, e)
	return ErrOffline
}

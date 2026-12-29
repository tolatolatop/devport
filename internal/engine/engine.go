// Package engine implements only the subset of the Docker Engine API needed by
// DevPort. It never pulls an image and never accepts bind mounts or runtime args.
package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed assets
var files embed.FS

type Engine struct {
	instance string
	client   *http.Client
	dial     func(context.Context) (net.Conn, error)
	base     string
}
type Spec struct {
	ID, Name, Image, Kind, Command string
	CPU, Memory, Version, Build    int
	Network                        bool
	ModelAPI                       bool
}
type M = map[string]any

const api = "/v1.44"
const ownerKey = "devport.instance"
const workspaceKey = "devport.workspace"
const buildKey = "devport.build"

func New(instance, endpoint, certDir string) (*Engine, error) {
	e := &Engine{instance: instance, base: "http://docker" + api}
	d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	switch {
	case strings.HasPrefix(endpoint, "unix://"):
		path := strings.TrimPrefix(endpoint, "unix://")
		if !filepath.IsAbs(path) {
			return nil, errors.New("expected an absolute Docker socket path")
		}
		e.dial = func(ctx context.Context) (net.Conn, error) { return d.DialContext(ctx, "unix", path) }
	case strings.HasPrefix(endpoint, "https://"):
		u, err := url.Parse(endpoint)
		if err != nil || u.Port() == "" || u.User != nil || u.Path != "" || certDir == "" {
			return nil, errors.New("remote docker requires https://host:port and client certificates")
		}
		cert, err := tls.LoadX509KeyPair(filepath.Join(certDir, "cert.pem"), filepath.Join(certDir, "key.pem"))
		if err != nil {
			return nil, err
		}
		ca, err := os.ReadFile(filepath.Join(certDir, "ca.pem"))
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			return nil, errors.New("invalid docker CA")
		}
		tlsd := tls.Dialer{NetDialer: &d, Config: &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12, RootCAs: pool, Certificates: []tls.Certificate{cert}}}
		e.dial = func(ctx context.Context) (net.Conn, error) { return tlsd.DialContext(ctx, "tcp", u.Host) }
		e.base = "http://" + u.Host + api // The custom dialer has already negotiated TLS.
	default:
		return nil, errors.New("only unix:// and mTLS https:// Docker endpoints are allowed")
	}
	e.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return e.dial(ctx) }, MaxIdleConnsPerHost: 12, IdleConnTimeout: 90 * time.Second}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	return e, nil
}

var ErrNotFound = errors.New("未找到 Docker 资源")
var ErrForeign = errors.New("目标 Docker 资源归属不匹配，已中止操作")
var ErrMissingImage = errors.New("本地缺少指定镜像，请先在相应 Docker 节点导入")

func (e *Engine) request(ctx context.Context, method, path string, in, out any) error {
	typ := "application/json"
	var rd io.Reader
	if in != nil {
		if data, ok := in.([]byte); ok {
			rd = bytes.NewReader(data)
			typ = "application/x-tar"
		} else {
			b, err := json.Marshal(in)
			if err != nil {
				return err
			}
			rd = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, e.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", typ)
	res, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return ErrNotFound
	}
	if res.StatusCode >= 400 {
		return fmt.Errorf("请求 Docker 失败 %s %s (%s)", method, strings.Split(path, "?")[0], res.Status)
	}
	if out == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(res.Body, 2<<20))
		return err
	}
	if buf, ok := out.(*bytes.Buffer); ok {
		_, err = io.Copy(buf, io.LimitReader(res.Body, 1<<20))
		return err
	}
	return json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(out)
}
func (e *Engine) Prefix(id string) string { return "dp-" + e.instance + "-" + id }
func (e *Engine) labels(id string) map[string]string {
	return map[string]string{ownerKey: e.instance, workspaceKey: id}
}
func (e *Engine) owns(id string, labels map[string]string) bool {
	return labels[ownerKey] == e.instance && labels[workspaceKey] == id
}

type inspect struct {
	ID    string
	State struct {
		Running   bool
		StartedAt string
	}
	Config struct{ Labels map[string]string }
}

func (e *Engine) inspect(ctx context.Context, id string) (inspect, error) {
	var result inspect
	err := e.request(ctx, "GET", "/containers/"+e.Prefix(id)+"/json", nil, &result)
	if err == nil && !e.owns(id, result.Config.Labels) {
		return inspect{}, ErrForeign
	}
	return result, err
}
func (e *Engine) Running(ctx context.Context, id string) (bool, error) {
	c, err := e.inspect(ctx, id)
	return c.State.Running, err
}
func (e *Engine) volume(ctx context.Context, id, suffix string, remove bool) error {
	name := e.Prefix(id) + suffix
	var v struct{ Labels map[string]string }
	err := e.request(ctx, "GET", "/volumes/"+name, nil, &v)
	if errors.Is(err, ErrNotFound) {
		if remove {
			return nil
		}
		err = e.request(ctx, "POST", "/volumes/create", M{"Name": name, "Labels": e.labels(id)}, &v)
	}
	if err != nil {
		return err
	}
	if !e.owns(id, v.Labels) {
		return ErrForeign
	}
	if remove {
		return e.request(ctx, "DELETE", "/volumes/"+name, nil, nil)
	}
	return nil
}
func (e *Engine) Stop(ctx context.Context, id string, remove bool) error {
	c, err := e.inspect(ctx, id)
	if err == nil {
		path := "/containers/" + c.ID
		if c.State.Running {
			if err = e.request(ctx, "POST", path+"/stop?t=5", nil, nil); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		if err = e.request(ctx, "DELETE", path+"?v=1", nil, nil); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	if remove {
		for _, suffix := range []string{"-work", "-home"} {
			if err = e.volume(ctx, id, suffix, true); err != nil {
				return err
			}
		}
	}
	return nil
}

var relayArchive = sync.OnceValues(func() ([]byte, error) {
	packed, err := files.Open("assets/relay.gz")
	if err != nil {
		return nil, errors.New("请执行 make build 构建工作区转发程序")
	}
	defer packed.Close()
	z, err := gzip.NewReader(packed)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	binary, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err = tw.WriteHeader(&tar.Header{Name: "devport-relay", Mode: 0555, Size: int64(len(binary))}); err != nil {
		return nil, err
	}
	if _, err = tw.Write(binary); err != nil {
		return nil, err
	}
	patch := []byte("- id: workspace-controller\n  config:\n    documentsDirectory: /workspace/Documents\n")
	if err = tw.WriteHeader(&tar.Header{Name: "devport-dsh.yml", Mode: 0444, Size: int64(len(patch))}); err != nil {
		return nil, err
	}
	if _, err = tw.Write(patch); err != nil {
		return nil, err
	}
	model, err := files.ReadFile("assets/model.yml")
	if err != nil {
		return nil, err
	}
	if err = tw.WriteHeader(&tar.Header{Name: "devport-model.yml", Mode: 0444, Size: int64(len(model))}); err != nil {
		return nil, err
	}
	if _, err = tw.Write(model); err != nil {
		return nil, err
	}
	if err = tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
})

func (e *Engine) Start(ctx context.Context, s Spec) error {
	// A link can drop after Docker starts the container but before the
	// master records success. Retrying that build must not replace it.
	labels := e.labels(s.ID)
	if s.Build > 0 {
		labels[buildKey] = strconv.Itoa(s.Build)
		c, err := e.inspect(ctx, s.ID)
		if err == nil && c.State.Running && c.Config.Labels[buildKey] == labels[buildKey] {
			return nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	// Resolve tags once and use the immutable local image ID for the actual create.
	var image struct{ ID string }
	err := e.request(ctx, "GET", "/images/"+url.PathEscape(s.Image)+"/json", nil, &image)
	if errors.Is(err, ErrNotFound) {
		return ErrMissingImage
	}
	if err != nil {
		return err
	}
	archive, err := relayArchive()
	if err != nil {
		return err
	}
	if err = e.Stop(ctx, s.ID, false); err != nil {
		return err
	}
	name := e.Prefix(s.ID)
	volumes := []M{{"Type": "volume", "Source": name + "-work", "Target": "/workspace"}}
	if err = e.volume(ctx, s.ID, "-work", false); err != nil {
		return err
	}
	env := []string{"HOME=/workspace", "TERM=xterm-256color"}
	entry := []string{"/bin/sh", "-c", "exec sleep 2147483647"}
	network := "none"
	if s.Network {
		network = "bridge"
	}
	user := ""
	if s.Kind == "dsh" {
		if err = e.volume(ctx, s.ID, "-home", false); err != nil {
			return err
		}
		volumes = append(volumes, M{"Type": "volume", "Source": name + "-home", "Target": "/home/node/.dsh"})
		user = "node"
		env = append(env, "DSH_HOME=/home/node/.dsh", "DSH_TELEMETRY_DISABLED=1", "DSH_DESKTOP_ENABLED=0", "DSH_BROWSER_USE_ENABLED=0")
		entry = []string{"dsh", "web", "--patch", "/opt/deepseek-harness/web.cordis.patch.yml", "--patch", "/devport-dsh.yml"}
		if s.ModelAPI {
			// A local marker is sufficient for the adapter. The upstream key
			// never enters Docker's environment or the workspace filesystem.
			env = append(env, "DEVPORT_LOCAL_MODEL=loopback")
			entry = append(entry, "--patch", "/devport-model.yml")
		}
		entry = append(entry, "--no-open")
	} else if s.Kind == "web" {
		entry = []string{"/bin/sh", "-c", s.Command}
	}
	config := M{"Image": image.ID, "Entrypoint": entry, "Cmd": []string{}, "WorkingDir": "/workspace", "Hostname": s.Name, "Env": env, "Labels": labels,
		"HostConfig": M{"NetworkMode": network, "Mounts": volumes, "NanoCpus": int64(s.CPU) * 1e9, "Memory": int64(s.Memory) << 20, "MemorySwap": int64(s.Memory) << 20, "PidsLimit": 512,
			"Init": true, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges:true"}, "LogConfig": M{"Type": "json-file", "Config": map[string]string{"max-size": "4m", "max-file": "2"}}}}
	if user != "" {
		config["User"] = user
	}
	var created struct{ ID string }
	if err = e.request(ctx, "POST", "/containers/create?name="+name, config, &created); err != nil {
		return err
	}
	path := "/containers/" + created.ID
	if err = e.request(ctx, "PUT", path+"/archive?path=/", archive, nil); err != nil {
		return err
	}
	return e.request(ctx, "POST", path+"/start", nil, nil)
}

var tokenRe = regexp.MustCompile(`[?&]token=([A-Za-z0-9_-]{10,512})`)

func (e *Engine) DSHToken(ctx context.Context, id string) (string, error) {
	c, err := e.inspect(ctx, id)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = e.request(ctx, "GET", "/containers/"+c.ID+"/logs?stdout=1&stderr=1&tail=800", nil, &buf)
	if err != nil {
		return "", err
	}
	matches := tokenRe.FindAllSubmatch(buf.Bytes(), -1)
	if len(matches) == 0 {
		return "", errors.New("DSH 启动凭据尚未就绪")
	}
	return string(matches[len(matches)-1][1]), nil
}
func (e *Engine) Ping(ctx context.Context) error { return e.request(ctx, "GET", "/_ping", nil, nil) }

func (e *Engine) Active(ctx context.Context) (map[string]bool, error) {
	filters, err := json.Marshal(map[string][]string{"label": {ownerKey + "=" + e.instance}})
	if err != nil {
		return nil, err
	}
	var list []struct {
		State  string
		Labels map[string]string
		Names  []string
	}
	err = e.request(ctx, "GET", "/containers/json?filters="+url.QueryEscape(string(filters)), nil, &list)
	if err != nil {
		return nil, err
	}
	result := make(map[string]bool, len(list))
	for _, c := range list {
		id := c.Labels[workspaceKey]
		if c.State == "running" && id != "" && e.owns(id, c.Labels) {
			for _, name := range c.Names {
				if name == "/"+e.Prefix(id) {
					result[id] = true
				}
			}
		}
	}
	return result, nil
}

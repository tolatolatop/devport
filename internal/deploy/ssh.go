// Package deploy installs and removes a single, instance-bound Linux service
// over SSH. Only fixed scripts run remotely. Credentials are request-local.
package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/tolatolatop/devport/internal/slave"
	"golang.org/x/crypto/ssh"
)

//go:embed assets *.sh devport-slave.service
var files embed.FS

type Target struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	Fingerprint string `json:"host_key_sha256"`
}

type Credentials struct {
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	Passphrase string `json:"passphrase"`
}

var hostname = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$")
var username = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_.-]{0,63}$")

func (t Target) Valid() bool {
	pin, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(t.Fingerprint, "SHA256:"))
	return (net.ParseIP(t.Host) != nil || hostname.MatchString(t.Host)) && username.MatchString(t.User) &&
		t.Port > 0 && t.Port <= 65535 && strings.HasPrefix(t.Fingerprint, "SHA256:") && err == nil && len(pin) == sha256.Size
}

func (c Credentials) Auth() (ssh.AuthMethod, error) {
	if (c.Password == "") == (c.PrivateKey == "") || c.PrivateKey == "" && c.Passphrase != "" {
		return nil, errors.New("请选择密码或 SSH 私钥中的一种")
	}
	if c.Password != "" {
		return ssh.Password(c.Password), nil
	}
	var signer ssh.Signer
	var err error
	if c.Passphrase == "" {
		signer, err = ssh.ParsePrivateKey([]byte(c.PrivateKey))
	} else {
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(c.PrivateKey), []byte(c.Passphrase))
	}
	if err != nil {
		return nil, errors.New("无法读取 SSH 私钥，请检查格式和口令")
	}
	return ssh.PublicKeys(signer), nil
}

var errPin = errors.New("SSH 主机指纹不匹配，已中止连接")

// ErrUnconfirmed means the service may already have been switched. In
// particular the VM may still present its new credential after SSH disappears.
var ErrUnconfirmed = errors.New("SSH 未返回执行结果，已保留登记，请检查目标服务和节点连接")

// Run dials a pinned host with a single credential. The caller may reserve a
// new token hash before installing it, without holding a DB lock during SSH.
func Run(ctx context.Context, t Target, auth ssh.AuthMethod, config slave.Config, remove bool) error {
	if !t.Valid() || !slave.ValidName(config.Name) || auth == nil {
		return errors.New("SSH 目标或节点名无效")
	}
	var err error
	script := "install.sh"
	owner := config.Instance + "/" + config.Name + "\n"
	var data io.Reader = strings.NewReader(owner)
	if remove {
		script = "uninstall.sh"
	} else {
		if err = config.Validate(); err != nil {
			return err
		}
		data, err = archive(config, owner)
		if err != nil {
			return err
		}
	}
	body, err := files.ReadFile(script)
	if err != nil {
		return err
	}
	cmd := "/bin/sh -c '" + strings.ReplaceAll(string(body), "'", "'\\''") + "' devport-slave"
	if remove {
		cmd += " --remote"
	}
	if t.User != "root" {
		cmd = "sudo -n -- " + cmd
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return errors.New("无法连接 SSH 主机，请检查地址、端口和网络")
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	cfg := &ssh.ClientConfig{
		User: t.User, Auth: []ssh.AuthMethod{auth},
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if ssh.FingerprintSHA256(k) != t.Fingerprint {
				return errPin
			}
			return nil
		},
	}
	clientConn, ch, requests, err := ssh.NewClientConn(conn, addr, cfg)
	if errors.Is(err, errPin) {
		return errPin
	}
	if err != nil {
		return errors.New("SSH 握手或认证失败，请检查用户名、凭据和主机指纹")
	}
	conn.SetDeadline(time.Time{})
	client := ssh.NewClient(clientConn, ch, requests)
	defer client.Close()
	s, err := client.NewSession()
	if err != nil {
		return errors.New("无法建立 SSH 会话")
	}
	defer s.Close()
	s.Stdin = data
	// Do not log remote stdout, stderr or wrapped errors. They may contain
	// untrusted content or credential material.
	if err = s.Start(cmd); err != nil {
		return errors.New("SSH 无法启动部署命令，请检查远端执行权限")
	}
	if err = s.Wait(); err == nil {
		return nil
	}
	var exit *ssh.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.Signal() != "" || exit.ExitStatus() >= 128 {
		return ErrUnconfirmed
	}
	switch exit.ExitStatus() {
	case 41:
		return errors.New("需要 Linux、systemd、root 权限和部署工具")
	case 42:
		return errors.New("目标主机正在执行另一项部署操作")
	case 43:
		return errors.New("部署文件校验失败")
	case 44:
		return errors.New("目标 CPU 架构与 slave 程序不一致")
	case 45:
		return errors.New("安装目录或服务归属不匹配，已中止操作")
	case 46:
		return errors.New("部署前检查失败，请确认 Docker、master 地址、网络和证书")
	case 47:
		return errors.New("systemd 启动失败，已执行回滚")
	case 48:
		return errors.New("服务恢复失败，请检查 systemd 和 /opt/.devport-slave.* 下的备份")
	case 49:
		return slave.ErrDockerCheck
	case 50:
		return slave.ErrMasterCheck
	case 51:
		return errors.New("无法建立节点 WebSocket，请检查代理是否支持 Upgrade")
	}
	return errors.New("SSH 操作失败，请检查免密 sudo、systemd 和目标磁盘")
}

func archive(c slave.Config, owner string) (io.Reader, error) {
	blob, err := files.ReadFile("assets/slave.gz")
	if err != nil {
		return nil, errors.New("请使用 make build 嵌入 slave 程序")
	}
	config, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var b, sums bytes.Buffer
	tw := tar.NewWriter(&b)
	add := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	for name, data := range map[string][]byte{
		"devport-slave.gz": blob, "config.json": config, "owner": []byte(owner), "arch": []byte(runtime.GOARCH),
		"uninstall": nil, "devport-slave.service": nil,
	} {
		if data == nil {
			path := name
			if name == "uninstall" {
				path = "uninstall.sh"
			}
			data, err = files.ReadFile(path)
			if err != nil {
				return nil, err
			}
		}
		if err := add(name, data); err != nil {
			return nil, err
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
	}
	if err := add("SHA256SUMS", sums.Bytes()); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &b, nil
}

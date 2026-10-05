package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// A stalled Pi (or a dropped Wi-Fi link) fails the sync instead of hanging it forever.
const ioTimeout = 60 * time.Second

type timeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *timeoutConn) Read(b []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(b)
}

func (c *timeoutConn) Write(b []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	return c.Conn.Write(b)
}

// dialPi logs in with the user's SSH key and verifies the Pi against known_hosts.
// No passwords are stored anywhere.
func dialPi(cfg Config) (*ssh.Client, error) {
	keyData, err := os.ReadFile(cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("can't read the SSH key %s: %w", cfg.KeyFile, err)
	}
	signer, err := ssh.ParsePrivateKey(keyData)
	if err != nil {
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			return nil, fmt.Errorf("the SSH key %s is protected by a passphrase; this app needs a key without one", cfg.KeyFile)
		}
		return nil, fmt.Errorf("can't parse the SSH key %s: %w", cfg.KeyFile, err)
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	hostKeyCallback, algorithms, err := hostKeyChecker(cfg, addr)
	if err != nil {
		return nil, err
	}
	conf := &ssh.ClientConfig{
		User:              cfg.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   hostKeyCallback,
		HostKeyAlgorithms: algorithms,
		Timeout:           10 * time.Second,
	}
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("can't reach the Pi at %s (is it on and on the same network?): %w", addr, err)
	}
	c, chans, reqs, err := ssh.NewClientConn(&timeoutConn{Conn: conn, timeout: ioTimeout}, addr, conf)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("SSH login to %s failed: %w", addr, err)
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// keepAlive pings the Pi while the user is looking at a confirmation screen, so the idle
// connection neither times out nor gets dropped by the router.
func keepAlive(client *ssh.Client, stop <-chan struct{}) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			_, _, _ = client.SendRequest("keepalive@openssh.com", true, nil)
		}
	}
}

func hostKeyChecker(cfg Config, addr string) (ssh.HostKeyCallback, []string, error) {
	trustOnce := fmt.Sprintf("open a terminal, run `ssh %s@%s` once, check the fingerprint and answer yes", cfg.User, cfg.Host)
	check, err := knownhosts.New(cfg.KnownHosts)
	if err != nil {
		return nil, nil, fmt.Errorf("can't read %s (%v). To trust the Pi, %s", cfg.KnownHosts, err, trustOnce)
	}
	callback := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := check(hostname, remote, key)
		var keyErr *knownhosts.KeyError
		if errors.As(err, &keyErr) {
			fp := ssh.FingerprintSHA256(key)
			if len(keyErr.Want) == 0 {
				return fmt.Errorf("the Pi isn't trusted yet (its fingerprint is %s). To trust it, %s", fp, trustOnce)
			}
			return fmt.Errorf("WARNING: the Pi's identity has changed (it now presents %s). Something may be impersonating it, so nothing was sent. If you reinstalled the Pi, remove its old line from %s", fp, cfg.KnownHosts)
		}
		return err
	}
	return callback, knownAlgorithms(cfg.KnownHosts, knownhosts.Normalize(addr)), nil
}

// knownAlgorithms asks the Pi for exactly the key types already trusted in known_hosts.
// Otherwise the client may negotiate a different key type than the one on file and report a
// false "identity changed".
func knownAlgorithms(file, host string) []string {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var algorithms []string
	seen := map[string]bool{}
	for len(data) > 0 {
		_, hosts, key, _, rest, err := ssh.ParseKnownHosts(data)
		if err != nil {
			break
		}
		data = rest
		for _, h := range hosts {
			if h != host {
				continue
			}
			names := []string{key.Type()}
			if key.Type() == ssh.KeyAlgoRSA {
				names = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
			}
			for _, n := range names {
				if !seen[n] {
					seen[n] = true
					algorithms = append(algorithms, n)
				}
			}
		}
	}
	return algorithms
}

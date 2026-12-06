// Package chaos delivers a Stripe webhook window to a local app with injected
// faults. Nothing here talks to Echopoint.
package chaos

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

const deliveryTimeout = 10 * time.Second

// Resolver turns a host name into addresses; tests replace it.
type Resolver func(ctx context.Context, host string) ([]net.IP, error)

// DefaultResolver uses the system resolver.
func DefaultResolver(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

// Target is a validated delivery target whose addresses are pinned. Every
// resolved loopback address is kept: `localhost` often resolves to [::1,
// 127.0.0.1] while the app listens on one of them only.
type Target struct {
	URL string
	IPs []net.IP
}

var errRedirectRefused = errors.New("the app answered with a redirect, which chaos refuses to follow")

// ParseTarget accepts an http(s) URL whose host resolves only to loopback
// addresses. It opens no connection to the target.
func ParseTarget(ctx context.Context, raw string, resolve Resolver) (*Target, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New(
			"--forward-to must be an http or https URL such as http://localhost:3000/webhooks/stripe",
		)
	}
	if u.User != nil {
		return nil, errors.New("--forward-to must not carry credentials")
	}
	host := u.Hostname()
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		if resolve == nil {
			resolve = DefaultResolver
		}
		resolved, resolveErr := resolve(ctx, host)
		if resolveErr != nil {
			return nil, fmt.Errorf("--forward-to host %q does not resolve: %w", host, resolveErr)
		}
		ips = resolved
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("--forward-to host %q resolves to no address", host)
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return nil, fmt.Errorf(
				"--forward-to host %q is not a loopback address; chaos only delivers to this machine (127.0.0.0/8 or ::1)",
				host,
			)
		}
	}
	return &Target{URL: raw, IPs: ips}, nil
}

// Client returns an HTTP client that only dials the pinned addresses, ignores
// proxies and refuses every redirect.
func (t *Target) Client() *http.Client {
	dialer := &net.Dialer{Timeout: deliveryTimeout}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var last error
			for _, ip := range t.IPs {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				last = dialErr
				if ctx.Err() != nil {
					break
				}
			}
			return nil, last
		},
		MaxIdleConnsPerHost: 8,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   deliveryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirectRefused
		},
	}
}

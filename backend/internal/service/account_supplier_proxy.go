package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"golang.org/x/net/proxy"
)

type supplierProxyForward struct {
	dial func(context.Context, string, string) (net.Conn, error)
}

func (d supplierProxyForward) Dial(network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return d.dial(ctx, network, address)
}
func (d supplierProxyForward) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.dial(ctx, network, address)
}

type supplierBufferedConn struct {
	net.Conn
	reader io.Reader
}

func (c *supplierBufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// Pin the target before CONNECT/SOCKS and independently validate the proxy
// socket. The transport retains the original target hostname for Host and TLS
// SNI, including when the proxy itself uses HTTPS with a different certificate.
func supplierProxyDialContext(endpoint *url.URL, policy urlvalidator.OutboundPolicy) func(context.Context, string, string) (net.Conn, error) {
	forward := supplierProxyForward{dial: urlvalidator.NewSafeDialContext(policy)}
	return func(ctx context.Context, network, address string) (connection net.Conn, err error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, urlvalidator.ErrOutboundTargetNotAllowed
		}
		if !policy.AllowPrivate {
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, urlvalidator.ErrOutboundTargetNotAllowed
			}
			for _, ip := range ips {
				if !urlvalidator.IsPublicResolvedIP(ip.Unmap()) {
					return nil, urlvalidator.ErrOutboundTargetNotAllowed
				}
			}
			address = net.JoinHostPort(ips[0].String(), port)
		}
		proxyPort := endpoint.Port()
		if proxyPort == "" {
			switch endpoint.Scheme {
			case "http":
				proxyPort = "80"
			case "https":
				proxyPort = "443"
			default:
				proxyPort = "1080"
			}
		}
		proxyAddress := net.JoinHostPort(endpoint.Hostname(), proxyPort)
		if endpoint.Scheme == "socks5" || endpoint.Scheme == "socks5h" {
			var auth *proxy.Auth
			if endpoint.User != nil {
				password, _ := endpoint.User.Password()
				auth = &proxy.Auth{User: endpoint.User.Username(), Password: password}
			}
			dialer, err := proxy.SOCKS5("tcp", proxyAddress, auth, forward)
			if err != nil {
				return nil, err
			}
			return dialer.(proxy.ContextDialer).DialContext(ctx, network, address)
		}
		connection, err = forward.DialContext(ctx, "tcp", proxyAddress)
		if err != nil {
			return nil, err
		}
		defer func() {
			if err != nil {
				_ = connection.Close()
			}
		}()
		deadline := time.Now().Add(10 * time.Second)
		if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
			deadline = limit
		}
		if err = connection.SetDeadline(deadline); err != nil {
			return connection, err
		}
		rawConnection := connection
		stop := context.AfterFunc(ctx, func() { _ = rawConnection.Close() })
		defer stop()
		if endpoint.Scheme == "https" {
			tunnel := tls.Client(connection, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: endpoint.Hostname()})
			if err = tunnel.HandshakeContext(ctx); err != nil {
				return connection, err
			}
			connection = tunnel
		}
		request := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: address}, Host: address, Header: make(http.Header)}
		if endpoint.User != nil {
			password, _ := endpoint.User.Password()
			request.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(endpoint.User.Username()+":"+password)))
		}
		if err = request.Write(connection); err != nil {
			return connection, err
		}
		reader := bufio.NewReader(io.LimitReader(connection, 32<<10))
		response, readErr := http.ReadResponse(reader, request)
		if readErr != nil || response.StatusCode != http.StatusOK {
			err = urlvalidator.ErrOutboundTargetNotAllowed
			return connection, err
		}
		buffered, _ := reader.Peek(reader.Buffered())
		prefetched := append([]byte(nil), buffered...)
		if err = connection.SetDeadline(time.Time{}); err != nil {
			return connection, err
		}
		return &supplierBufferedConn{Conn: connection, reader: io.MultiReader(bytes.NewReader(prefetched), connection)}, nil
	}
}

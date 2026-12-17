package remotecommand

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// StreamTTY closes the exec's upstream socket on cancellation. A graceful SPDY
// stream reset can leave the container runtime's PTY and its client running.
func StreamTTY(ctx context.Context, config *rest.Config, target *url.URL, options remotecommand.StreamOptions) error {
	tlsConfig, err := rest.TLSConfigFor(config)
	if err != nil {
		return err
	}
	proxy := config.Proxy
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}
	dialer, err := spdy.NewRoundTripperWithProxy(tlsConfig, proxy)
	if err != nil {
		return err
	}
	upgrade := &ttyUpgrade{SpdyRoundTripper: dialer, ctx: ctx}
	defer upgrade.close()
	transport, err := rest.HTTPWrappersForConfig(config, upgrade)
	if err != nil {
		return err
	}
	executor, err := remotecommand.NewSPDYExecutorForTransports(transport, upgrade, http.MethodPost, target)
	if err != nil {
		return err
	}
	err = executor.StreamWithContext(ctx, options)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

type ttyUpgrade struct {
	*spdy.SpdyRoundTripper
	ctx         context.Context
	conn        net.Conn
	stopClosing func() bool
}

func (u *ttyUpgrade) close() {
	if u.conn != nil {
		u.stopClosing()
		u.conn.Close()
		u.conn = nil
	}
}

func (u *ttyUpgrade) RoundTrip(req *http.Request) (*http.Response, error) {
	u.close()
	req = req.Clone(req.Context())
	req.Header.Add(httpstream.HeaderConnection, httpstream.HeaderUpgrade)
	req.Header.Add(httpstream.HeaderUpgrade, spdy.HeaderSpdy31)
	conn, err := u.Dial(req)
	if err != nil {
		return nil, err
	}
	u.stopClosing = context.AfterFunc(req.Context(), func() { conn.Close() })
	reader := bufio.NewReader(conn)
	u.conn = bufferedConn{Conn: conn, reader: reader}
	return http.ReadResponse(reader, req)
}

func (u *ttyUpgrade) NewConnection(response *http.Response) (httpstream.Connection, error) {
	if response.StatusCode != http.StatusSwitchingProtocols ||
		!strings.Contains(strings.ToLower(response.Header.Get(httpstream.HeaderConnection)), "upgrade") ||
		!strings.Contains(strings.ToLower(response.Header.Get(httpstream.HeaderUpgrade)), strings.ToLower(spdy.HeaderSpdy31)) {
		return u.SpdyRoundTripper.NewConnection(response)
	}
	conn, err := spdy.NewClientConnectionWithPings(u.conn, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return ttyConnection{Connection: conn, upgrade: u}, nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

type ttyConnection struct {
	httpstream.Connection
	upgrade *ttyUpgrade
}

func (c ttyConnection) Close() error {
	if c.upgrade.ctx.Err() != nil {
		// Close the socket before client-go can reset the individual streams.
		c.upgrade.close()
		return nil
	}
	return c.Connection.Close()
}

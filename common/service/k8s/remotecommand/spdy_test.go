package remotecommand

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

func TestStreamTTYClosesSocketOnCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peerResult := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			peerResult <- err
			return
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		conn.SetDeadline(deadline)
		fmt.Fprint(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: SPDY/3.1\r\nX-Stream-Protocol-Version: v4.channel.k8s.io\r\n\r\n")
		if err := rw.Flush(); err != nil {
			peerResult <- err
			return
		}
		// Consume the first SYN_STREAM frame without acknowledging it.
		var header [8]byte
		if _, err := io.ReadFull(rw, header[:]); err != nil {
			peerResult <- err
			return
		}
		length := int64(binary.BigEndian.Uint32(header[4:]) & 0x00ffffff)
		if _, err := io.CopyN(io.Discard, rw, length); err != nil {
			peerResult <- err
			return
		}
		cancel()
		if b, err := rw.ReadByte(); !errors.Is(err, io.EOF) {
			peerResult <- fmt.Errorf("expected socket EOF, got byte %02x and error %v", b, err)
			return
		}
		peerResult <- nil
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	err = StreamTTY(ctx, &rest.Config{BearerToken: "test-token"}, target, remotecommand.StreamOptions{Tty: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("StreamTTY returned %v, want context canceled", err)
	}
	select {
	case err := <-peerResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("peer did not observe cancellation")
	}
}

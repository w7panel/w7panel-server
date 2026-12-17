package terminal

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	localcommand "github.com/w7panel/w7panel/common/service/k8s/remotecommand"
	"k8s.io/client-go/tools/remotecommand"
)

func TestTerminalSessionWebSocketOutput(t *testing.T) {
	sessions := make(chan *TerminalSession, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		sessions <- NewTerminalSession(conn)
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session := <-sessions
	defer session.Close()
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct{ chunk, frame string }{
		{"\x1b[31m\xe4\xbd", "\x1b[31m"},
		{"\xa0\xf0", "你"},
		{"\x9f", ""},
		{"\x98\x80\x1b[0m", "😀\x1b[0m"},
		{"ok\xff\xe2", "ok"},
		{"A\xef\xbf\xbd", "A�"},
	} {
		chunk := []byte(step.chunk)
		n, err := session.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatalf("Write(%q) = %d, %v", step.chunk, n, err)
		}
		clear(chunk) // A pending rune must outlive the caller's read buffer.
		if step.frame == "" {
			continue
		}
		kind, frame, err := client.ReadMessage()
		if err != nil || kind != websocket.TextMessage || !utf8.Valid(frame) || string(frame) != step.frame {
			t.Fatalf("ReadMessage after Write(%q) = %d, %q, %v; want text %q", step.chunk, kind, frame, err, step.frame)
		}
	}
	if got := session.GetWriterBytes(); !bytes.Equal(got, []byte{0xff, 0xe2}) {
		t.Fatalf("buffered invalid bytes = %x, want ff e2", got)
	}
}

func TestTerminalSessionWithoutWebSocketPreservesBytes(t *testing.T) {
	session := NewTerminalSession(nil)
	defer session.Close()
	output := []byte("\x00\xff\xe4\xbd\xa0\xf0")
	for _, chunk := range [][]byte{output[:4], output[4:]} {
		n, err := session.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatalf("Write(%x) = %d, %v", chunk, n, err)
		}
	}
	if got := session.GetWriterBytes(); !bytes.Equal(got, output) {
		t.Fatalf("output = %x, want %x", got, output)
	}
}

func TestTerminalSessionLocalPTYResize(t *testing.T) {
	if _, err := exec.LookPath("stty"); err != nil {
		t.Skip("stty is required to check the PTY size")
	}
	done := make(chan error, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		session := NewTerminalSession(conn)
		defer session.Close()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		session.SetContext(ctx)
		cmd := exec.Command("/bin/sh", "-c", `stty -echo
printf 'ready\n'
IFS= read -r input
while [ "$(stty size)" != '37 123' ]; do sleep 0.02; done
printf '37 123 %s\n' "$input"
IFS= read -r unused`)
		done <- localcommand.NewLocalExecutor(cmd).StreamWithContext(session.Context(), remotecommand.StreamOptions{
			Stdin: session, Stdout: session, Stderr: session, Tty: true, TerminalSizeQueue: session,
		})
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	readUntil := func(want string) {
		t.Helper()
		var output strings.Builder
		for !strings.Contains(output.String(), want) {
			kind, frame, err := client.ReadMessage()
			if err != nil || kind != websocket.TextMessage {
				t.Fatalf("read PTY output %q before %q: %v, frame type %d", output.String(), want, err, kind)
			}
			output.Write(frame)
		}
	}
	readUntil("ready\r\n")
	var resize [4]byte
	binary.LittleEndian.PutUint16(resize[:2], 37)
	binary.LittleEndian.PutUint16(resize[2:], 123)
	if err := client.WriteMessage(websocket.BinaryMessage, resize[:]); err != nil {
		t.Fatal(err)
	}
	if err := client.WriteMessage(websocket.TextMessage, []byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	readUntil("37 123 hello\r\n")
	if err := client.WriteMessage(websocket.TextMessage, []byte("\n")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

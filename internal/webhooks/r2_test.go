package webhooks

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The refusal names only what is checked
// (loopback, link-local, unspecified, multicast); private ranges are sent
// to on purpose.
func TestRefusedAddressSaysOnlyWhatIsChecked(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer svc.Shutdown(context.Background())
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.SendTest(context.Background(), 1, wh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a.Error, "private") || !strings.Contains(a.Error, "loopback, link-local, unspecified or multicast") {
		t.Errorf("error = %q, want it to name only loopback, link-local, unspecified and multicast", a.Error)
	}
	for _, ip := range []string{"10.1.2.3", "172.16.0.9", "192.168.1.20", "100.64.0.1", "fd00::1"} {
		if err := checkIP(net.ParseIP(ip), false); err != nil {
			t.Errorf("private address %s is refused: %v", ip, err)
		}
	}
}

// An attempt that cannot be stored is written to
// the log, with the webhook's id and never its address.
func TestAttemptThatCannotBeStoredIsLogged(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	var out syncBuffer
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick(),
		Log: slog.New(slog.NewTextHandler(&out, nil))})
	defer svc.Shutdown(context.Background())
	address := hookURL(t, srv, "/hook-"+marker)
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", address)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`CREATE TRIGGER refuse_attempts BEFORE INSERT ON webhook_attempts BEGIN SELECT RAISE(ABORT, 'attempts refused'); END`); err != nil {
		t.Fatal(err)
	}
	_, _ = svc.SendTest(context.Background(), 1, wh.ID)
	got := out.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, "attempts refused") || !strings.Contains(got, "webhook=") {
		t.Errorf("log = %q, want a warning naming the webhook and the error", got)
	}
	if strings.Contains(got, marker) || strings.Contains(got, "hooks.example.test") {
		t.Errorf("log = %q holds the webhook's address", got)
	}
}

package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/anesthetised/lotsman/api/lotsman/v1/lotsmanv1connect"
)

// The fake daemon sends one frame, then holds the response open until the
// proxy cancels its request. No sockets or wall-clock sleeps are needed.
type operatorStreamDaemon struct{}

func (operatorStreamDaemon) RoundTrip(r *http.Request) (*http.Response, error) {
	reader, writer := io.Pipe()
	go func() {
		io.WriteString(writer, "frame")
		<-r.Context().Done()
		writer.Close()
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: reader}, nil
}

func TestOperatorWatchSessionLifetime(t *testing.T) {
	for _, tc := range []struct{ cause, procedure string }{
		{"passkey revoked", lotsmanv1connect.StatusServiceWatchProcedure},
		{"signed out", lotsmanv1connect.HostServiceWatchProcedure},
		{"idle expiry", lotsmanv1connect.ConnectionServiceWatchProcedure},
		{"absolute expiry", lotsmanv1connect.StatusServiceWatchProcedure},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newAuthPanel(t)
				clk := &clock{now: p.now}
				p.auth.now = clk.Now
				key, target := p.signedIn("laptop")
				_, other := p.signedIn("phone")
				if tc.cause == "signed out" {
					other = sessionOf(t, p.login(key)) // same passkey, separate session
				}
				h := newAPI(Scopes, WithLinks(p.auth, nil), operatorStreamDaemon{}, discardLog())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				open := func(cookie *http.Cookie) <-chan struct{} {
					r := rpc(tc.procedure, "").WithContext(ctx)
					r.AddCookie(cookie)
					w := httptest.NewRecorder()
					done := make(chan struct{})
					go func() {
						h.ServeHTTP(w, r)
						close(done)
					}()
					synctest.Wait()
					if got := w.Body.String(); got != "frame" {
						t.Fatalf("opening stream: got %q", got)
					}
					return done
				}
				targetDone, otherDone := open(target), open(other)
				switch tc.cause {
				case "passkey revoked":
					var id int64
					if err := p.db.QueryRow("SELECT id FROM passkeys WHERE name = 'laptop'").Scan(&id); err != nil {
						t.Fatal(err)
					}
					wantStatus(t, "revoke", p.post("/auth/passkeys/revoke", map[string]int64{"id": id}, other), http.StatusOK, "")
				case "signed out":
					wantStatus(t, "logout", p.post("/auth/logout", struct{}{}, target), http.StatusNoContent, "")
				case "idle expiry":
					clk.add(sessionIdle - time.Second)
					time.Sleep(35 * time.Second) // an idle stream check must leave seen_at alone
					synctest.Wait()
					if got := p.call(operatorRPC, other); got != "" {
						t.Fatalf("keep other session active: %s", got)
					}
					clk.add(time.Second)
				case "absolute expiry":
					// Keep the session recently active while reaching its age limit.
					if _, err := p.db.Exec("UPDATE sessions SET created_at = ? WHERE id_hash = ?", clk.Now().Add(-sessionMax).Unix(), hashSecret(target.Value)); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(35 * time.Second)
				synctest.Wait()
				select {
				case <-targetDone:
				default:
					t.Error("affected Watch still open after 35 seconds")
				}
				select {
				case <-otherDone:
					t.Error("other session's Watch ended")
				default:
				}
				if got := p.call(tc.procedure, target); got != "unauthenticated" {
					t.Errorf("new Watch with ended session: code %q", got)
				}
			})
		})
	}
}

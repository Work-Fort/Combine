package certexpiry

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestExpiredCertIsNeverAccepted(t *testing.T) {
	expired := &x509.Certificate{NotAfter: time.Now().Add(-time.Second)}
	valid := &x509.Certificate{NotAfter: time.Now().Add(time.Hour)}
	client, server := net.Pipe()
	defer client.Close()
	conn := &expiringConn{Conn: server}
	defer conn.Close()
	state := func(c *x509.Certificate) tls.ConnectionState {
		return tls.ConnectionState{PeerCertificates: []*x509.Certificate{c}}
	}
	if err := VerifyConnection(conn)(state(expired)); !errors.Is(err, errClientCertExpired) {
		t.Errorf("handshake with an expired certificate: %v", err)
	}
	if err := VerifyConnection(conn)(state(valid)); err != nil {
		t.Errorf("handshake: %v", err)
	}
	if err := VerifyConnection(server)(state(valid)); err == nil {
		t.Error("accepted a connection that can't be ended")
	}

	h := Refuse(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for cert, want := range map[*x509.Certificate]int{expired: 401, valid: 200} {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
		s := state(cert)
		r.TLS = &s
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || (w.Header().Get("Connection") == "close") != (want == 401) {
			t.Errorf("request = %d %v, want %d", w.Code, w.Header(), want)
		}
	}
}

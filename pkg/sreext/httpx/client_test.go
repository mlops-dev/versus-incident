package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, client *http.Client, url string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

// Loopback is never reachable through this client, with or without the private
// range opened: a model-influenced URL must not be able to hit a local service.
func TestClient_LoopbackIsBlockedEvenWhenPrivateIsAllowed(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()
	for _, allowPrivate := range []bool{false, true} {
		err := get(t, NewClient(allowPrivate, false), srv.URL)
		if err == nil {
			t.Fatalf("allowPrivate=%v: loopback request succeeded", allowPrivate)
		}
		if !strings.Contains(err.Error(), "not permitted") {
			t.Fatalf("allowPrivate=%v: err = %v; want a destination-not-permitted error", allowPrivate, err)
		}
	}
	if hit {
		t.Fatal("the loopback server was reached")
	}
}

func TestClient_CloudMetadataAddressesAreBlocked(t *testing.T) {
	for _, target := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		for _, allowPrivate := range []bool{false, true} {
			if err := get(t, NewClient(allowPrivate, false), target); err == nil {
				t.Errorf("allowPrivate=%v: %s was reachable", allowPrivate, target)
			}
		}
	}
}

func TestClient_PrivateRangeIsBlockedUnlessAllowed(t *testing.T) {
	// 10.255.255.1 is private and unrouted here; with the range closed the
	// dial is refused by policy before any connection attempt.
	err := get(t, NewClient(false, false), "http://10.255.255.1:9/")
	if err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("err = %v; want the private destination refused by policy", err)
	}
}

// Redirects are never followed: a credential must not be forwarded to a
// different origin.
func TestClient_RefusesRedirects(t *testing.T) {
	client := NewClient(false, false)
	if client.CheckRedirect == nil {
		t.Fatal("no redirect policy")
	}
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/next", nil)
	if err := client.CheckRedirect(req, []*http.Request{{}}); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect = %v; want http.ErrUseLastResponse", err)
	}
}

func TestClient_IgnoresAmbientProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
	transport, ok := NewClient(false, false).Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T; want *http.Transport", NewClient(false, false).Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("an ambient proxy would route requests around the destination checks")
	}
}

func TestClient_TLSVerificationDefaultsOn(t *testing.T) {
	transport := NewClient(false, false).Transport.(*http.Transport)
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS verification must be on by default")
	}
	if transport.TLSClientConfig.MinVersion < 0x0303 { // TLS 1.2
		t.Fatalf("minimum TLS version = %#x; want TLS 1.2 or newer", transport.TLSClientConfig.MinVersion)
	}
	relaxed := NewClient(false, true).Transport.(*http.Transport)
	if !relaxed.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("the insecure option was not applied")
	}
}

func TestClient_HasABoundedTimeout(t *testing.T) {
	if got := NewClient(false, false).Timeout; got != DefaultTimeout || got <= 0 {
		t.Fatalf("timeout = %v; want the bounded default %v", got, DefaultTimeout)
	}
}

// Each client owns its transport so one tool's relaxed TLS setting cannot leak
// into another tool's client.
func TestClient_ClientsDoNotShareTransports(t *testing.T) {
	strict, relaxed := NewClient(false, false), NewClient(false, true)
	if strict.Transport == relaxed.Transport {
		t.Fatal("clients share a transport")
	}
	if strict.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify {
		t.Fatal("the strict client picked up the relaxed setting")
	}
}

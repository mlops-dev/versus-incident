// Package httpx builds the egress-guarded HTTP client that every sreext tool
// reaching an external or in-cluster endpoint shares. Routing all outbound
// reads through one builder keeps the SSRF posture uniform: the transport
// refuses redirects (so a credential cannot be forwarded cross-origin),
// re-resolves and validates every dialed address, and blocks cloud metadata
// endpoints. Tools differ only in whether they may reach private/in-cluster
// addresses and whether TLS verification is relaxed for a private CA.
package httpx

import (
	"net/http"
	"time"

	"github.com/VersusControl/versus-incident/pkg/providerhttp"
)

// DefaultTimeout bounds a single read so a slow backend cannot stall analysis.
const DefaultTimeout = 15 * time.Second

// NewClient returns an HTTP client whose transport applies the provider egress
// policy. allowPrivate opens private/loopback destinations (needed for an
// in-cluster endpoint); insecure relaxes TLS verification (needed only for a
// trusted private CA). Both default off for a public endpoint.
func NewClient(allowPrivate, insecure bool) *http.Client {
	policy := providerhttp.Policy{AllowPrivate: allowPrivate, InsecureSkipVerify: insecure}
	return &http.Client{
		Transport:     providerhttp.NewTransport(policy),
		Timeout:       DefaultTimeout,
		CheckRedirect: providerhttp.RefuseRedirects,
	}
}

// Package config loads the sreext settings from their own YAML file, without
// modifying the core Config struct. A separate loader lets each capability add
// its configuration as data (endpoints, scopes, limits) rather than as code
// constants, and leaves the upstream config types untouched so the fork stays
// mergeable. The file follows the convention the core already uses for
// agent_sources.yaml and tools.yaml: one file per concern, one loader per file.
//
// Secret values never live in this file: configuration carries the mounted
// directory a credential is read from, not the credential itself.
package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"

	"github.com/VersusControl/versus-incident/pkg/providerhttp"
)

// configPath is where the binary expects the sreext settings, relative to its
// working directory like the core's own config files. It is fixed rather than
// overridable so every deployment, and the chart that renders it, agree on one
// location.
const configPath = "config/sreext.yaml"

// maxCommentsLimit bounds jira.max_comments so a misconfiguration cannot turn
// one issue fetch into an unbounded model prompt.
const maxCommentsLimit = 200

// DefaultMaxModelCalls is the cap on model calls in one chat turn when
// chat.max_model_calls is unset. Each call may request several tools, and the
// turn ends with an answer rather than an error when the cap is reached, so
// the cap is a budget for how far one answer investigates.
const DefaultMaxModelCalls = 128

// DefaultAnalyzeMaxModelCalls is the cap on model calls in one analyze run
// when analyze.max_model_calls is unset. It is lower than the chat default
// because a run usually reaches its time limit first, and a lower cap keeps
// the prompt that grows with every call smaller.
const DefaultAnalyzeMaxModelCalls = 64

// maxModelCallsLimit bounds chat.max_model_calls and analyze.max_model_calls. Every call resends the whole
// conversation including earlier tool results, so the prompt grows with each
// call and an unbounded cap would only end at the model's context limit.
const maxModelCallsLimit = 1024

// DefaultMaxContextBytes is the size, in bytes, above which the oldest tool
// results of a turn or run are replaced by a short notice. Within one turn
// every model call resends the turn's earlier tool results, and nothing else
// bounds that. 1 MiB of tool output, mostly JSON, is roughly 350k to 500k
// tokens, well inside a 1M-token model while leaving room for the prompt,
// the tool definitions and the reply.
const DefaultMaxContextBytes = 1 << 20

// Bounds of max_context_bytes. Below the minimum a few tool results would
// already be trimmed; above the maximum no current model can take the input.
const (
	minContextBytes = 64 << 10
	maxContextBytes = 16 << 20
)

// maxPersonaBytes bounds the persona text, inline or from a file. The text is
// added to the system prompt of every chat turn, so its size is paid for on
// every request.
const maxPersonaBytes = 8 << 10

// envReference matches a braced environment reference, ${NAME}. Only this form
// is expanded: free text such as a persona prompt legitimately contains a bare
// "$" (a price, a shell prompt) that must come through unchanged.
var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandEnv(s string) string {
	return envReference.ReplaceAllStringFunc(s, func(reference string) string {
		return os.Getenv(reference[2 : len(reference)-1])
	})
}

// jiraProjectScope matches a Jira project key. The scope is interpolated into
// JQL unquoted, so anything beyond a plain key (spaces, operators, quotes)
// would change the query rather than name a project.
var jiraProjectScope = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// Root is the decoded `sreext` block. Each capability owns one sub-block so a
// capability is enabled and tuned purely through configuration. A zero Root
// (missing file or missing block) leaves every capability disabled, which keeps
// the core agent's behavior unchanged.
type Root struct {
	Jira    JiraConfig    `mapstructure:"jira"`
	Argo    ArgoConfig    `mapstructure:"argo"`
	Persona PersonaConfig `mapstructure:"persona"`
	Auth    AuthConfig    `mapstructure:"auth"`
	Chat    ChatConfig    `mapstructure:"chat"`
	Analyze AnalyzeConfig `mapstructure:"analyze"`
}

// AnalyzeConfig bounds one analyze run.
type AnalyzeConfig struct {
	// MaxModelCalls caps the model calls one run may make. 0 uses
	// DefaultAnalyzeMaxModelCalls.
	MaxModelCalls int `mapstructure:"max_model_calls"`
	// MaxContextBytes bounds the conversation sent to the model in one run.
	// 0 uses DefaultMaxContextBytes.
	MaxContextBytes int `mapstructure:"max_context_bytes"`
}

// ContextBytes returns the configured bound, or the default when it is unset.
func (c AnalyzeConfig) ContextBytes() int { return contextBytes(c.MaxContextBytes) }

func contextBytes(configured int) int {
	if configured <= 0 {
		return DefaultMaxContextBytes
	}
	return configured
}

func validContextBytes(n int) bool {
	return n == 0 || (n >= minContextBytes && n <= maxContextBytes)
}

// ModelCalls returns the configured cap, or the default when it is unset.
func (c AnalyzeConfig) ModelCalls() int {
	if c.MaxModelCalls <= 0 {
		return DefaultAnalyzeMaxModelCalls
	}
	return c.MaxModelCalls
}

// ChatConfig bounds one chat turn.
type ChatConfig struct {
	// MaxModelCalls caps the model calls one turn may make. 0 uses
	// DefaultMaxModelCalls.
	MaxModelCalls int `mapstructure:"max_model_calls"`
	// MaxContextBytes bounds the conversation sent to the model in one turn.
	// 0 uses DefaultMaxContextBytes.
	MaxContextBytes int `mapstructure:"max_context_bytes"`
}

// ContextBytes returns the configured bound, or the default when it is unset.
func (c ChatConfig) ContextBytes() int { return contextBytes(c.MaxContextBytes) }

// ModelCalls returns the configured cap, or the default when it is unset.
func (c ChatConfig) ModelCalls() int {
	if c.MaxModelCalls <= 0 {
		return DefaultMaxModelCalls
	}
	return c.MaxModelCalls
}

// AuthConfig identifies users from an OpenID Connect ID token that an
// authenticating proxy in front of the app (for example oauth2-proxy) forwards
// with each request. The app does not run a login flow itself; it verifies the
// token's signature, issuer, audience and expiry against the identity
// provider's published keys, so a forged or replayed header is rejected.
//
// A verified user gets the same permissions as a gateway-secret user and a
// private set of chat sessions. Requests without a token are left to the
// gateway secret, which remains the break-glass way in.
type AuthConfig struct {
	Enable bool `mapstructure:"enable"`
	// IssuerURL is the OIDC issuer, e.g. https://sso.example.com/realms/main.
	// Its discovery document supplies the signing keys.
	IssuerURL string `mapstructure:"issuer_url"`
	// ClientID is the client the token must be issued to (its audience): the
	// client the proxy signs users in with.
	ClientID string `mapstructure:"client_id"`
	// TokenHeader is the request header carrying the ID token. "Authorization"
	// expects a Bearer token; any other header carries the bare token.
	TokenHeader string `mapstructure:"token_header"`
	// IdentityClaims lists the claims tried in order for the name recorded as
	// the requester. Chat sessions are keyed by issuer and subject instead, so
	// a changed email address does not orphan a user's history.
	IdentityClaims []string `mapstructure:"identity_claims"`
	// AllowedGroups, when set, admits only tokens whose GroupsClaim contains at
	// least one of these groups. Empty admits any user of the client.
	AllowedGroups []string `mapstructure:"allowed_groups"`
	GroupsClaim   string   `mapstructure:"groups_claim"`
}

// Defaults applied when an enabled auth block leaves a field empty.
const (
	defaultTokenHeader = "Authorization"
	defaultGroupsClaim = "groups"
)

var defaultIdentityClaims = []string{"email", "preferred_username", "sub"}

// withDefaults fills the optional fields of an enabled auth block.
func (a AuthConfig) withDefaults() AuthConfig {
	if !a.Enable {
		return a
	}
	if strings.TrimSpace(a.TokenHeader) == "" {
		a.TokenHeader = defaultTokenHeader
	}
	if len(a.IdentityClaims) == 0 {
		a.IdentityClaims = append([]string(nil), defaultIdentityClaims...)
	}
	if strings.TrimSpace(a.GroupsClaim) == "" {
		a.GroupsClaim = defaultGroupsClaim
	}
	return a
}

func (a AuthConfig) validate() []error {
	if !a.Enable {
		return nil
	}
	var problems []error
	issuer, err := url.Parse(strings.TrimSpace(a.IssuerURL))
	switch {
	case strings.TrimSpace(a.IssuerURL) == "":
		problems = append(problems, errors.New("sreext.auth.issuer_url is required when sreext.auth.enable is true"))
	case err != nil || (issuer.Scheme != "https" && issuer.Scheme != "http") || issuer.Host == "" || issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "":
		problems = append(problems, fmt.Errorf("sreext.auth.issuer_url %q must be an http(s) URL without credentials, query or fragment", a.IssuerURL))
	}
	if strings.TrimSpace(a.ClientID) == "" {
		problems = append(problems, errors.New("sreext.auth.client_id is required when sreext.auth.enable is true"))
	}
	if !headerName.MatchString(a.TokenHeader) {
		problems = append(problems, fmt.Errorf("sreext.auth.token_header %q is not a valid header name", a.TokenHeader))
	}
	for _, claim := range a.IdentityClaims {
		if strings.TrimSpace(claim) == "" {
			problems = append(problems, errors.New("sreext.auth.identity_claims must not contain an empty claim name"))
			break
		}
	}
	for _, group := range a.AllowedGroups {
		if strings.TrimSpace(group) == "" {
			problems = append(problems, errors.New("sreext.auth.allowed_groups must not contain an empty group"))
			break
		}
	}
	return problems
}

// headerName matches an HTTP header field name (an RFC 9110 token).
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// PersonaConfig sets the tone of the chat agent. It changes how the agent
// speaks and nothing else: which tools it uses and how it grounds its answers
// stay the same.
//
// The style text comes from Prompt when it is set, otherwise from File. Prompt
// wins so that a deployment whose defaults name a File can still override the
// voice with inline text without also having to clear File.
type PersonaConfig struct {
	Enable bool `mapstructure:"enable"`
	// Prompt is inline style text, with example exchanges if wanted.
	Prompt string `mapstructure:"prompt"`
	// File is a path to the style text. A relative path is resolved against
	// the directory holding the settings file, so the file shipped next to it
	// is found wherever the settings file is mounted from.
	File string `mapstructure:"file"`
	// Text is the style text in effect, filled in at load time from Prompt or
	// File. It is not a setting.
	Text string `mapstructure:"-"`
}

// resolve fills in Text. It reads File only when the persona is enabled and no
// inline Prompt overrides it, so a disabled or overridden persona never fails
// because of a missing file.
func (p *PersonaConfig) resolve(configDir string) error {
	p.Text = ""
	if !p.Enable {
		return nil
	}
	if strings.TrimSpace(p.Prompt) != "" {
		p.Text = p.Prompt
		return nil
	}
	if strings.TrimSpace(p.File) == "" {
		return nil
	}
	path := p.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(configDir, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("sreext.persona.file: %w", err)
	}
	defer f.Close()
	// Read one byte past the limit so an oversize file is reported instead of
	// being silently cut, possibly in the middle of an instruction.
	raw, err := io.ReadAll(io.LimitReader(f, maxPersonaBytes+1))
	if err != nil {
		return fmt.Errorf("sreext.persona.file: %w", err)
	}
	if len(raw) > maxPersonaBytes {
		return fmt.Errorf("sreext.persona.file %q is larger than %d bytes", p.File, maxPersonaBytes)
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("sreext.persona.file %q is not valid UTF-8 text", p.File)
	}
	p.Text = string(raw)
	return nil
}

// JiraConfig configures the read-only Jira lookup tools. Enable is the single
// switch that adds or removes the tools; when false the contributor yields no
// tools and analysis proceeds without Jira.
type JiraConfig struct {
	Enable bool `mapstructure:"enable"`
	// CloudID identifies the Jira Cloud tenant. It may be set here for a
	// static tenant, or left blank and read from SecretDir/cloud-id when the
	// tenant id is provisioned alongside the access token.
	CloudID string `mapstructure:"cloud_id"`
	// SecretDir is the mounted directory holding the credential files
	// (access-token and, optionally, cloud-id). The directory is read at call
	// time so a rotated token is picked up without a restart.
	SecretDir string `mapstructure:"secret_dir"`
	// ProjectScope, when set, is prepended to every model-supplied JQL as
	// `project = <scope> AND (<jql>)` so a search cannot range outside the
	// operator-approved project. It must be a bare project key. Blank leaves
	// the model's JQL unscoped.
	ProjectScope string `mapstructure:"project_scope"`
	// MaxComments bounds how many comments a single issue fetch returns so a
	// large issue cannot blow up the model context. Zero selects the default.
	MaxComments int `mapstructure:"max_comments"`
	// AllowPrivate permits requests to private/loopback addresses, needed when
	// the Jira endpoint is reached through an in-cluster proxy. For Jira Cloud
	// (api.atlassian.com) it stays false.
	AllowPrivate bool `mapstructure:"allow_private"`
	// InsecureSkipVerify disables TLS verification; only for a trusted
	// in-cluster proxy with a private CA. Default false.
	InsecureSkipVerify bool `mapstructure:"insecure_skip_verify"`
}

// ArgoConfig configures the read-only Argo Workflows analysis tool. The Argo
// Workflows server runs in server auth mode, which carries out requests under
// its own service account, so no client credential is configured here.
type ArgoConfig struct {
	Enable bool `mapstructure:"enable"`
	// Endpoint is the in-cluster Argo Workflows server origin, e.g.
	// http://argo-workflows-server.argo:2746. It is reached over the cluster
	// network; private-address access is always permitted for it.
	Endpoint string `mapstructure:"endpoint"`
	// InsecureSkipVerify disables TLS verification; set when the server serves
	// a private CA. Default false.
	InsecureSkipVerify bool `mapstructure:"insecure_skip_verify"`
}

// Validate reports every problem in an enabled capability, so a misconfigured
// deployment is told what to fix instead of running with a tool that fails on
// first use. A disabled capability is never checked: its fields are inert.
func (r Root) Validate() error {
	var problems []error
	if n := len(r.Persona.Prompt); n > maxPersonaBytes {
		problems = append(problems, fmt.Errorf("sreext.persona.prompt is %d bytes; the limit is %d", n, maxPersonaBytes))
	}
	if p := r.Persona; p.Enable && strings.TrimSpace(p.Prompt) == "" && strings.TrimSpace(p.Text) == "" {
		problems = append(problems, errors.New("sreext.persona.enable is true but neither sreext.persona.prompt nor sreext.persona.file provides any text"))
	}
	if j := r.Jira; j.Enable {
		if strings.TrimSpace(j.SecretDir) == "" {
			problems = append(problems, errors.New("sreext.jira.secret_dir is required when sreext.jira.enable is true"))
		}
		if scope := strings.TrimSpace(j.ProjectScope); scope != "" && !jiraProjectScope.MatchString(scope) {
			problems = append(problems, fmt.Errorf("sreext.jira.project_scope %q must be a bare Jira project key such as OPS", j.ProjectScope))
		}
		if j.MaxComments < 0 || j.MaxComments > maxCommentsLimit {
			problems = append(problems, fmt.Errorf("sreext.jira.max_comments %d must be between 0 and %d", j.MaxComments, maxCommentsLimit))
		}
	}
	if n := r.Chat.MaxModelCalls; n < 0 || n > maxModelCallsLimit {
		problems = append(problems, fmt.Errorf("sreext.chat.max_model_calls %d must be between 0 and %d", n, maxModelCallsLimit))
	}
	if n := r.Analyze.MaxModelCalls; n < 0 || n > maxModelCallsLimit {
		problems = append(problems, fmt.Errorf("sreext.analyze.max_model_calls %d must be between 0 and %d", n, maxModelCallsLimit))
	}
	if n := r.Chat.MaxContextBytes; !validContextBytes(n) {
		problems = append(problems, fmt.Errorf("sreext.chat.max_context_bytes %d must be 0 or between %d and %d", n, minContextBytes, maxContextBytes))
	}
	if n := r.Analyze.MaxContextBytes; !validContextBytes(n) {
		problems = append(problems, fmt.Errorf("sreext.analyze.max_context_bytes %d must be 0 or between %d and %d", n, minContextBytes, maxContextBytes))
	}
	problems = append(problems, r.Auth.withDefaults().validate()...)
	if a := r.Argo; a.Enable {
		if strings.TrimSpace(a.Endpoint) == "" {
			problems = append(problems, errors.New("sreext.argo.endpoint is required when sreext.argo.enable is true"))
		} else if _, err := providerhttp.NormalizeOrigin(a.Endpoint); err != nil {
			problems = append(problems, fmt.Errorf("sreext.argo.endpoint must be an http(s) origin such as http://argo-workflows-server.argo:2746: %w", err))
		}
	}
	return errors.Join(problems...)
}

var (
	loadOnce sync.Once
	loaded   Root
	loadErr  error
)

// Load reads and caches the sreext settings once per process. A missing file or
// a missing `sreext` key is not an error: it yields a zero Root so every
// capability stays disabled. A malformed file, or an enabled capability with
// unusable settings, is an error.
func Load() (Root, error) {
	loadOnce.Do(func() {
		loaded, loadErr = loadFrom(configPath)
	})
	return loaded, loadErr
}

// loadFrom runs the read -> env-expand -> decode -> validate pipeline against
// one path. It is separated from Load so tests can exercise it repeatedly
// without consuming the process-wide sync.Once.
func loadFrom(path string) (Root, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		// A missing file means nothing sreext-specific is configured; leave
		// every capability disabled rather than failing the agent.
		if os.IsNotExist(err) {
			return Root{}, nil
		}
		return Root{}, fmt.Errorf("sreext config: read %q: %w", path, err)
	}

	// Expand ${VAR} on the raw document before parsing, so a value such as a
	// secret directory can be supplied by the environment. Expanding the text
	// keeps viper's decoding of non-string types (bool, int) intact, which an
	// after-parse per-key override would disturb.
	expanded := expandEnv(string(raw))

	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(strings.NewReader(expanded)); err != nil {
		return Root{}, fmt.Errorf("sreext config: parse %q: %w", path, err)
	}

	sub := v.Sub("sreext")
	if sub == nil {
		return Root{}, nil
	}
	var root Root
	if err := sub.Unmarshal(&root, func(dc *mapstructure.DecoderConfig) {
		dc.TagName = "mapstructure"
		dc.ErrorUnused = true // a misspelled key must fail, not silently disable a tool
	}); err != nil {
		return Root{}, fmt.Errorf("sreext config: decode sreext block: %w", err)
	}
	if err := root.Persona.resolve(filepath.Dir(path)); err != nil {
		return Root{}, fmt.Errorf("sreext config: %w", err)
	}
	root.Auth = root.Auth.withDefaults()
	if err := root.Validate(); err != nil {
		return Root{}, fmt.Errorf("sreext config: %w", err)
	}
	return root, nil
}

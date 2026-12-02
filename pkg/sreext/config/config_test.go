package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sreext.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFrom_MissingFileIsDisabled(t *testing.T) {
	root, err := loadFrom(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil {
		t.Fatalf("missing file must not error: %v", err)
	}
	if root.Jira.Enable || root.Argo.Enable {
		t.Fatal("missing file must leave every capability disabled")
	}
}

func TestLoadFrom_NoSreextKeyIsDisabled(t *testing.T) {
	root, err := loadFrom(writeConfig(t, "name: versus\nport: 3000\n"))
	if err != nil {
		t.Fatal(err)
	}
	if root.Jira.Enable || root.Argo.Enable {
		t.Fatal("absent sreext block must leave every capability disabled")
	}
}

func TestLoadFrom_EmptyFileIsDisabled(t *testing.T) {
	root, err := loadFrom(writeConfig(t, ""))
	if err != nil || root.Jira.Enable || root.Argo.Enable {
		t.Fatalf("empty file: root=%+v err=%v; want disabled and no error", root, err)
	}
}

func TestLoadFrom_DecodesEveryField(t *testing.T) {
	root, err := loadFrom(writeConfig(t, `
sreext:
  jira:
    enable: true
    cloud_id: cid-123
    secret_dir: /mnt/secrets/jira
    project_scope: OPS
    max_comments: 5
    allow_private: true
    insecure_skip_verify: true
  argo:
    enable: true
    endpoint: http://argo-workflows-server.argo:2746
    insecure_skip_verify: true
`))
	if err != nil {
		t.Fatal(err)
	}
	want := Root{
		Jira: JiraConfig{Enable: true, CloudID: "cid-123", SecretDir: "/mnt/secrets/jira", ProjectScope: "OPS", MaxComments: 5, AllowPrivate: true, InsecureSkipVerify: true},
		Argo: ArgoConfig{Enable: true, Endpoint: "http://argo-workflows-server.argo:2746", InsecureSkipVerify: true},
	}
	if !reflect.DeepEqual(root, want) {
		t.Fatalf("decoded = %+v\nwant     %+v", root, want)
	}
}

func TestLoadFrom_ExpandsEnv(t *testing.T) {
	t.Setenv("JIRA_SECRET_DIR", "/run/jira")
	root, err := loadFrom(writeConfig(t, `
sreext:
  jira:
    enable: true
    secret_dir: ${JIRA_SECRET_DIR}
`))
	if err != nil {
		t.Fatal(err)
	}
	if root.Jira.SecretDir != "/run/jira" {
		t.Fatalf("secret_dir = %q; want expanded env value", root.Jira.SecretDir)
	}
}

// Free text such as a persona prompt contains bare dollar signs. Only the braced
// ${NAME} form is an environment reference; anything else must come through.
func TestLoadFrom_OnlyBracedReferencesAreExpanded(t *testing.T) {
	t.Setenv("HOME", "/should/not/appear")
	t.Setenv("SREEXT_TEST_NAME", "expanded")
	root, err := loadFrom(writeConfig(t, `
sreext:
  persona:
    prompt: 'cost $5, run $HOME, $(date), ${SREEXT_TEST_NAME}, $ alone, ${ broken, ${1BAD}'
`))
	if err != nil {
		t.Fatal(err)
	}
	const want = `cost $5, run $HOME, $(date), expanded, $ alone, ${ broken, ${1BAD}`
	if root.Persona.Prompt != want {
		t.Fatalf("prompt = %q\nwant     %q", root.Persona.Prompt, want)
	}
}

func TestLoadFrom_DecodesPersonaPreservingMultilineKoreanText(t *testing.T) {
	root, err := loadFrom(writeConfig(t, "sreext:\n  persona:\n    prompt: |\n      반말로 짧게 답한다.\n      \"응\", '오키'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "반말로 짧게 답한다.\n\"응\", '오키'\n"; root.Persona.Prompt != want {
		t.Fatalf("prompt = %q; want %q", root.Persona.Prompt, want)
	}
}

// writePersonaSetup writes a settings file and, when body is non-nil, a persona
// file next to it, mirroring the image layout.
func writePersonaSetup(t *testing.T, settings string, personaPath string, body []byte) string {
	t.Helper()
	dir := t.TempDir()
	if body != nil {
		full := filepath.Join(dir, personaPath)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "sreext.yaml")
	if err := os.WriteFile(path, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPersonaFileIsResolvedAgainstTheSettingsDirectory(t *testing.T) {
	path := writePersonaSetup(t, "sreext:\n  persona:\n    enable: true\n    file: persona/voice.md\n", "persona/voice.md", []byte("짧게 반말로"))
	root, err := loadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if root.Persona.Text != "짧게 반말로" {
		t.Fatalf("text = %q; want the file content", root.Persona.Text)
	}
}

func TestPersonaAbsoluteFilePathIsUsedAsIs(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "voice.md")
	if err := os.WriteFile(elsewhere, []byte("ABS"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writePersonaSetup(t, "sreext:\n  persona:\n    enable: true\n    file: "+elsewhere+"\n", "", nil)
	root, err := loadFrom(path)
	if err != nil || root.Persona.Text != "ABS" {
		t.Fatalf("text = %q err = %v; want the absolute file content", root.Persona.Text, err)
	}
}

// Inline text overrides a file so the chart's default file never has to be
// cleared to use inline text, and the file is not even read.
func TestPersonaInlinePromptWinsAndFileIsNotRead(t *testing.T) {
	path := writePersonaSetup(t, "sreext:\n  persona:\n    enable: true\n    file: persona/missing.md\n    prompt: INLINE\n", "", nil)
	root, err := loadFrom(path)
	if err != nil {
		t.Fatalf("a missing file must not matter when inline text is set: %v", err)
	}
	if root.Persona.Text != "INLINE" {
		t.Fatalf("text = %q; want the inline prompt", root.Persona.Text)
	}
}

// A disabled persona is inert, including its file reference.
func TestPersonaDisabledDoesNotReadTheFile(t *testing.T) {
	path := writePersonaSetup(t, "sreext:\n  persona:\n    enable: false\n    file: persona/missing.md\n", "", nil)
	root, err := loadFrom(path)
	if err != nil || root.Persona.Text != "" {
		t.Fatalf("text = %q err = %v; want an inert disabled persona", root.Persona.Text, err)
	}
}

func TestPersonaFileProblemsAreErrors(t *testing.T) {
	cases := []struct {
		name string
		body []byte
		file string
		want string
	}{
		{"missing file", nil, "persona/missing.md", "sreext.persona.file"},
		{"oversize file", []byte(strings.Repeat("a", maxPersonaBytes+1)), "persona/voice.md", "larger than"},
		{"not UTF-8", []byte{0xff, 0xfe, 'a'}, "persona/voice.md", "UTF-8"},
		{"directory instead of file", nil, "persona", "sreext.persona.file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writePersonaSetup(t, "sreext:\n  persona:\n    enable: true\n    file: "+tc.file+"\n", "persona/voice.md", tc.body)
			if tc.name == "directory instead of file" {
				if err := os.MkdirAll(filepath.Join(filepath.Dir(path), "persona"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			_, err := loadFrom(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v; want one mentioning %q", err, tc.want)
			}
		})
	}
}

func TestPersonaFileAtTheSizeLimitIsAccepted(t *testing.T) {
	path := writePersonaSetup(t, "sreext:\n  persona:\n    enable: true\n    file: v.md\n", "v.md", []byte(strings.Repeat("a", maxPersonaBytes)))
	if _, err := loadFrom(path); err != nil {
		t.Fatalf("a file exactly at the limit must load: %v", err)
	}
}

// Turning the persona on without giving it any text is a mistake, not a
// request for the default voice.
func TestPersonaEnabledWithoutTextIsAnError(t *testing.T) {
	for _, body := range []string{
		"sreext:\n  persona:\n    enable: true\n",
		"sreext:\n  persona:\n    enable: true\n    prompt: '   '\n",
		"sreext:\n  persona:\n    enable: true\n    file: v.md\n",
	} {
		path := writePersonaSetup(t, body, "v.md", []byte("  \n\t"))
		if _, err := loadFrom(path); err == nil || !strings.Contains(err.Error(), "sreext.persona.enable") {
			t.Errorf("settings:\n%s\nerr = %v; want an empty-persona error", body, err)
		}
	}
}

// Text is filled in by the loader; it is not a setting an operator can supply.
func TestPersonaTextIsNotAConfigurableKey(t *testing.T) {
	if _, err := loadFrom(writeConfig(t, "sreext:\n  persona:\n    enable: true\n    text: injected\n")); err == nil {
		t.Fatal("persona.text was accepted as a setting")
	}
}

func TestValidate_PersonaSizeLimit(t *testing.T) {
	atLimit := Root{Persona: PersonaConfig{Prompt: strings.Repeat("a", maxPersonaBytes)}}
	if err := atLimit.Validate(); err != nil {
		t.Fatalf("a prompt at the limit must be accepted: %v", err)
	}
	over := Root{Persona: PersonaConfig{Prompt: strings.Repeat("a", maxPersonaBytes+1)}}
	if err := over.Validate(); err == nil || !strings.Contains(err.Error(), "sreext.persona.prompt") {
		t.Fatalf("err = %v; want a persona size error", err)
	}
	// The limit is in bytes, and Korean is three bytes per character.
	korean := Root{Persona: PersonaConfig{Prompt: strings.Repeat("한", maxPersonaBytes/3+1)}}
	if err := korean.Validate(); err == nil {
		t.Fatal("a Korean prompt over the byte limit must be rejected")
	}
}

// A disabled capability is inert, but the persona has no switch: it applies
// whenever text is present, so its limit is always checked.
func TestValidate_PersonaIsCheckedEvenWhenToolsAreOff(t *testing.T) {
	err := Root{Persona: PersonaConfig{Prompt: strings.Repeat("a", maxPersonaBytes+1)}}.Validate()
	if err == nil {
		t.Fatal("want an error")
	}
}

// An unset variable expands to nothing; for a required field that must surface
// as a validation error instead of a tool that fails on first use.
func TestLoadFrom_UnsetEnvInRequiredFieldIsRejected(t *testing.T) {
	t.Setenv("SREEXT_TEST_UNSET", "")
	_, err := loadFrom(writeConfig(t, `
sreext:
  jira:
    enable: true
    secret_dir: ${SREEXT_TEST_UNSET}
`))
	if err == nil || !strings.Contains(err.Error(), "secret_dir") {
		t.Fatalf("err = %v; want a secret_dir error", err)
	}
}

func TestLoadFrom_MalformedYAMLIsAnError(t *testing.T) {
	if _, err := loadFrom(writeConfig(t, "sreext: [unclosed")); err == nil {
		t.Fatal("malformed YAML must be an error, not silently disabled")
	}
}

func TestLoadFrom_WrongTypeIsAnError(t *testing.T) {
	_, err := loadFrom(writeConfig(t, "sreext:\n  jira:\n    enable: maybe\n"))
	if err == nil {
		t.Fatal("a non-boolean enable must be an error")
	}
}

// A misspelled key (for example camelCase from a values file) must fail loudly:
// silently ignoring it would leave a tool disabled or unscoped.
func TestLoadFrom_UnknownKeyIsRejected(t *testing.T) {
	for _, body := range []string{
		"sreext:\n  jira:\n    enable: true\n    secretDir: /x\n",
		"sreext:\n  argo:\n    endpoint: http://a:1\n    enabled: true\n",
		"sreext:\n  confluence:\n    enable: true\n",
	} {
		if _, err := loadFrom(writeConfig(t, body)); err == nil {
			t.Fatalf("unknown key accepted in:\n%s", body)
		}
	}
}

func TestValidate(t *testing.T) {
	validJira := JiraConfig{Enable: true, SecretDir: "/mnt/jira"}
	validArgo := ArgoConfig{Enable: true, Endpoint: "http://argo-workflows-server.argo:2746"}

	cases := []struct {
		name    string
		root    Root
		wantErr string // substring; empty means valid
	}{
		{"zero root is valid", Root{}, ""},
		{"valid jira", Root{Jira: validJira}, ""},
		{"valid argo", Root{Argo: validArgo}, ""},
		{"jira without secret dir", Root{Jira: JiraConfig{Enable: true}}, "sreext.jira.secret_dir"},
		{"jira blank secret dir", Root{Jira: JiraConfig{Enable: true, SecretDir: "   "}}, "sreext.jira.secret_dir"},
		{"jira scope with space", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", ProjectScope: "MY PROJECT"}}, "project_scope"},
		{"jira scope with operator", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", ProjectScope: "OPS OR project = X"}}, "project_scope"},
		{"jira scope with quote", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", ProjectScope: `OPS"`}}, "project_scope"},
		{"jira scope starting with digit", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", ProjectScope: "1OPS"}}, "project_scope"},
		{"jira scope plain key", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", ProjectScope: "OPS_2"}}, ""},
		{"jira negative comments", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", MaxComments: -1}}, "max_comments"},
		{"jira too many comments", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", MaxComments: maxCommentsLimit + 1}}, "max_comments"},
		{"jira comments at limit", Root{Jira: JiraConfig{Enable: true, SecretDir: "/m", MaxComments: maxCommentsLimit}}, ""},
		{"argo without endpoint", Root{Argo: ArgoConfig{Enable: true}}, "sreext.argo.endpoint"},
		{"argo non-http endpoint", Root{Argo: ArgoConfig{Enable: true, Endpoint: "ftp://argo:21"}}, "sreext.argo.endpoint"},
		{"argo endpoint with credentials", Root{Argo: ArgoConfig{Enable: true, Endpoint: "http://user:pw@argo:2746"}}, "sreext.argo.endpoint"},
		{"argo endpoint with path", Root{Argo: ArgoConfig{Enable: true, Endpoint: "http://argo:2746/api"}}, "sreext.argo.endpoint"},
		{"argo endpoint without scheme", Root{Argo: ArgoConfig{Enable: true, Endpoint: "argo:2746"}}, "sreext.argo.endpoint"},
		// Disabled capabilities are inert: their fields are never checked.
		{"disabled jira ignores bad fields", Root{Jira: JiraConfig{ProjectScope: "bad scope", MaxComments: -9}}, ""},
		{"disabled argo ignores bad endpoint", Root{Argo: ArgoConfig{Endpoint: "nonsense"}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.root.Validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("want error containing %q, got nil", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

// All problems are reported together so an operator fixes them in one pass.
func TestValidate_ReportsEveryProblem(t *testing.T) {
	err := Root{
		Jira: JiraConfig{Enable: true, ProjectScope: "bad scope"},
		Argo: ArgoConfig{Enable: true},
	}.Validate()
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"sreext.jira.secret_dir", "project_scope", "sreext.argo.endpoint"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

// The sample baked into the image must load under the strict rules (unknown keys
// are errors), leave every tool off, and turn on the shipped persona read from
// the file next to it.
func TestShippedSampleLoadsWithToolsOffAndPersonaOn(t *testing.T) {
	root, err := loadFrom(filepath.Join("..", "..", "..", "config", "sreext.yaml"))
	if err != nil {
		t.Fatalf("config/sreext.yaml does not load: %v", err)
	}
	if root.Jira != (JiraConfig{}) || root.Argo != (ArgoConfig{}) {
		t.Fatalf("the shipped sample enables a tool: %+v", root)
	}
	shipped, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "persona", "heobot.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !root.Persona.Enable || root.Persona.Prompt != "" || root.Persona.Text != string(shipped) {
		t.Fatalf("persona = enable %v prompt %q text %d bytes; want enabled with the shipped file (%d bytes)",
			root.Persona.Enable, root.Persona.Prompt, len(root.Persona.Text), len(shipped))
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "sreext.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// The sample must document every key the loader accepts, so an operator can
	// discover them; this fails when a field is added without a sample entry.
	for _, key := range []string{"enable", "cloud_id", "secret_dir", "project_scope", "max_comments", "endpoint", "prompt", "file", "issuer_url", "client_id"} {
		if !strings.Contains(string(raw), key+":") {
			t.Errorf("sample does not mention %q", key)
		}
	}
}

// The process-wide loader reads a fixed relative path; with no such file in the
// package directory it must degrade to everything-disabled.
func TestLoad_NoFileIsDisabled(t *testing.T) {
	root, err := Load()
	if err != nil || root.Jira.Enable || root.Argo.Enable {
		t.Fatalf("Load() = %+v, %v; want disabled and no error", root, err)
	}
}

func TestLoadFrom_AuthDefaultsApplyOnlyWhenEnabled(t *testing.T) {
	root, err := loadFrom(writeConfig(t, "sreext:\n  auth:\n    enable: true\n    issuer_url: https://sso.example.com/realms/main\n    client_id: heobot\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := root.Auth
	if a.TokenHeader != "Authorization" || a.GroupsClaim != "groups" || !reflect.DeepEqual(a.IdentityClaims, []string{"email", "preferred_username", "sub"}) {
		t.Fatalf("auth = %+v; want the documented defaults", a)
	}
	off, err := loadFrom(writeConfig(t, "sreext:\n  auth:\n    enable: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(off.Auth, AuthConfig{}) {
		t.Fatalf("disabled auth = %+v; want it left empty", off.Auth)
	}
}

func TestLoadFrom_AuthExplicitValuesWin(t *testing.T) {
	root, err := loadFrom(writeConfig(t, `
sreext:
  auth:
    enable: true
    issuer_url: https://sso.example.com/realms/main
    client_id: heobot
    token_header: X-Forwarded-Id-Token
    identity_claims: [preferred_username]
    allowed_groups: [sre, mlops]
    groups_claim: roles
`))
	if err != nil {
		t.Fatal(err)
	}
	want := AuthConfig{Enable: true, IssuerURL: "https://sso.example.com/realms/main", ClientID: "heobot", TokenHeader: "X-Forwarded-Id-Token",
		IdentityClaims: []string{"preferred_username"}, AllowedGroups: []string{"sre", "mlops"}, GroupsClaim: "roles"}
	if !reflect.DeepEqual(root.Auth, want) {
		t.Fatalf("auth = %+v\nwant  %+v", root.Auth, want)
	}
}

func TestValidate_Auth(t *testing.T) {
	ok := AuthConfig{Enable: true, IssuerURL: "https://sso.example.com/realms/main", ClientID: "heobot"}
	cases := []struct {
		name    string
		change  func(*AuthConfig)
		wantErr string
	}{
		{"valid", func(*AuthConfig) {}, ""},
		{"plain http issuer is allowed", func(a *AuthConfig) { a.IssuerURL = "http://keycloak.auth:8080/realms/main" }, ""},
		{"missing issuer", func(a *AuthConfig) { a.IssuerURL = "" }, "sreext.auth.issuer_url is required"},
		{"issuer without scheme", func(a *AuthConfig) { a.IssuerURL = "sso.example.com/realms/main" }, "sreext.auth.issuer_url"},
		{"issuer with other scheme", func(a *AuthConfig) { a.IssuerURL = "ftp://sso.example.com" }, "sreext.auth.issuer_url"},
		{"issuer with credentials", func(a *AuthConfig) { a.IssuerURL = "https://u:p@sso.example.com" }, "sreext.auth.issuer_url"},
		{"issuer with query", func(a *AuthConfig) { a.IssuerURL = "https://sso.example.com?x=1" }, "sreext.auth.issuer_url"},
		{"issuer with fragment", func(a *AuthConfig) { a.IssuerURL = "https://sso.example.com#x" }, "sreext.auth.issuer_url"},
		{"missing client", func(a *AuthConfig) { a.ClientID = " " }, "sreext.auth.client_id"},
		{"bad header", func(a *AuthConfig) { a.TokenHeader = "Bad Header" }, "sreext.auth.token_header"},
		{"empty claim", func(a *AuthConfig) { a.IdentityClaims = []string{"email", " "} }, "identity_claims"},
		{"empty group", func(a *AuthConfig) { a.AllowedGroups = []string{""} }, "allowed_groups"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := ok
			tc.change(&a)
			err := Root{Auth: a}.Validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v; want one containing %q", err, tc.wantErr)
			}
		})
	}
	if err := (Root{Auth: AuthConfig{IssuerURL: "nonsense", TokenHeader: "bad header"}}).Validate(); err != nil {
		t.Fatalf("a disabled auth block must not be checked: %v", err)
	}
}

func TestContextBytesDefaultAndBounds(t *testing.T) {
	if got := (ChatConfig{}).ContextBytes(); got != DefaultMaxContextBytes {
		t.Fatalf("chat unset = %d, want %d", got, DefaultMaxContextBytes)
	}
	if got := (AnalyzeConfig{MaxContextBytes: 512 << 10}).ContextBytes(); got != 512<<10 {
		t.Fatalf("analyze set = %d, want %d", got, 512<<10)
	}
	for _, bad := range []int{-1, minContextBytes - 1, maxContextBytes + 1} {
		if err := (Root{Chat: ChatConfig{MaxContextBytes: bad}}).Validate(); err == nil {
			t.Fatalf("chat max_context_bytes %d passed validation", bad)
		}
		if err := (Root{Analyze: AnalyzeConfig{MaxContextBytes: bad}}).Validate(); err == nil {
			t.Fatalf("analyze max_context_bytes %d passed validation", bad)
		}
	}
	for _, good := range []int{0, minContextBytes, maxContextBytes} {
		if err := (Root{Chat: ChatConfig{MaxContextBytes: good}, Analyze: AnalyzeConfig{MaxContextBytes: good}}).Validate(); err != nil {
			t.Fatalf("max_context_bytes %d rejected: %v", good, err)
		}
	}
}

func TestAnalyzeModelCallsDefaultAndBounds(t *testing.T) {
	if got := (AnalyzeConfig{}).ModelCalls(); got != DefaultAnalyzeMaxModelCalls {
		t.Fatalf("unset = %d, want %d", got, DefaultAnalyzeMaxModelCalls)
	}
	if got := (AnalyzeConfig{MaxModelCalls: 20}).ModelCalls(); got != 20 {
		t.Fatalf("set = %d, want 20", got)
	}
	for _, bad := range []int{-1, maxModelCallsLimit + 1} {
		if err := (Root{Analyze: AnalyzeConfig{MaxModelCalls: bad}}).Validate(); err == nil {
			t.Fatalf("max_model_calls %d passed validation", bad)
		}
	}
}

func TestChatModelCallsDefaultAndBounds(t *testing.T) {
	if got := (ChatConfig{}).ModelCalls(); got != DefaultMaxModelCalls {
		t.Fatalf("unset = %d, want %d", got, DefaultMaxModelCalls)
	}
	if got := (ChatConfig{MaxModelCalls: 40}).ModelCalls(); got != 40 {
		t.Fatalf("set = %d, want 40", got)
	}
	for _, bad := range []int{-1, maxModelCallsLimit + 1} {
		if err := (Root{Chat: ChatConfig{MaxModelCalls: bad}}).Validate(); err == nil {
			t.Fatalf("max_model_calls %d passed validation", bad)
		}
	}
	for _, good := range []int{0, 1, maxModelCallsLimit} {
		if err := (Root{Chat: ChatConfig{MaxModelCalls: good}}).Validate(); err != nil {
			t.Fatalf("max_model_calls %d rejected: %v", good, err)
		}
	}
}

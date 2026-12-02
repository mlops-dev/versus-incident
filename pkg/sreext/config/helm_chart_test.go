package config

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The chart renders config/sreext.yaml. These tests render it and load the
// result through the real loader, which rejects unknown keys and validates
// enabled tools, so a template that emits the wrong key, an unquoted value or a
// persona that breaks YAML fails here instead of disabling the tools in a pod.

const chartDir = "../../../helm/versus-incident"

// shippedPersona is the persona file the image carries at /app/config/persona.
const shippedPersona = "../../../config/persona/heobot.md"

// chartTestsEnv turns an unrenderable chart into a failure rather than a skip;
// the chart test script sets it once it has vendored the subcharts.
const chartTestsEnv = "VERSUS_HELM_CHART_TESTS"

func requireChart(t *testing.T) {
	t.Helper()
	_, helmErr := exec.LookPath("helm")
	_, vendorErr := os.Stat(filepath.Join(chartDir, "charts"))
	if helmErr == nil && vendorErr == nil {
		return
	}
	if os.Getenv(chartTestsEnv) == "1" {
		t.Fatalf("%s=1 but the chart cannot be rendered (helm: %v, subcharts: %v)", chartTestsEnv, helmErr, vendorErr)
	}
	t.Skip("needs helm and vendored subcharts; run helm/versus-incident/tests/run.sh")
}

type renderedDoc struct {
	Kind     string                `yaml:"kind"`
	Metadata struct{ Name string } `yaml:"metadata"`
	Data     map[string]string     `yaml:"data"`
	Spec     struct {
		Template struct {
			Spec struct {
				Volumes []struct {
					Name   string `yaml:"name"`
					Secret *struct {
						SecretName string `yaml:"secretName"`
						Items      []struct {
							Key  string `yaml:"key"`
							Path string `yaml:"path"`
						} `yaml:"items"`
					} `yaml:"secret"`
				} `yaml:"volumes"`
				Containers []struct {
					VolumeMounts []struct {
						Name      string `yaml:"name"`
						MountPath string `yaml:"mountPath"`
						SubPath   string `yaml:"subPath"`
						ReadOnly  bool   `yaml:"readOnly"`
					} `yaml:"volumeMounts"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

func render(t *testing.T, args ...string) []renderedDoc {
	t.Helper()
	cmd := exec.Command("helm", append([]string{"template", "sreext", chartDir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template %v: %v\n%s", args, err, stderr.String())
	}
	var docs []renderedDoc
	dec := yaml.NewDecoder(bytes.NewReader(stdout.Bytes()))
	for {
		var doc renderedDoc
		if err := dec.Decode(&doc); err != nil {
			break
		}
		docs = append(docs, doc)
	}
	return docs
}

// loadRendered loads the rendered sreext.yaml through the real loader.
func loadRendered(t *testing.T, docs []renderedDoc) Root {
	t.Helper()
	for _, doc := range docs {
		if body, ok := doc.Data["sreext.yaml"]; ok && doc.Kind == "ConfigMap" {
			// Reproduce the image layout: the chart mounts only sreext.yaml over
			// /app/config, and the persona file it points to comes from the image.
			dir := t.TempDir()
			shipped, err := os.ReadFile(shippedPersona)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dir, "persona"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "persona", "heobot.md"), shipped, 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "sreext.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := loadFrom(path)
			if err != nil {
				t.Fatalf("rendered sreext.yaml does not load: %v\n---\n%s", err, body)
			}
			return root
		}
	}
	t.Fatal("no ConfigMap carries sreext.yaml")
	return Root{}
}

func deployment(t *testing.T, docs []renderedDoc) renderedDoc {
	t.Helper()
	for _, doc := range docs {
		if doc.Kind == "Deployment" {
			return doc
		}
	}
	t.Fatal("no Deployment rendered")
	return renderedDoc{}
}

// The maximal scenario sets every field to a non-zero value, so comparing the
// loaded result field by field proves the chart can express each setting and
// maps it to the right key.
func TestHelmChartSreextLoads(t *testing.T) {
	requireChart(t)
	docs := render(t, "-f", filepath.Join(chartDir, "tests", "22-sreext.yaml"))
	root := loadRendered(t, docs)

	want := Root{
		Jira: JiraConfig{
			Enable: true, CloudID: "cloud-123", SecretDir: "/mnt/secrets/jira", ProjectScope: "OPS",
			MaxComments: 5, AllowPrivate: true, InsecureSkipVerify: true,
		},
		Argo: ArgoConfig{Enable: true, Endpoint: "http://argo-workflows-server.argo:2746", InsecureSkipVerify: true},
	}
	// Inline text set in values wins over the default file.
	const inline = "반말로 짧게 답한다. \"응\", '오키' 정도로 받는다.\n비용 $5, 쉘은 $HOME, 백슬래시 \\n 도 그대로.\n"
	want.Persona = PersonaConfig{Enable: true, File: "persona/heobot.md", Prompt: inline, Text: inline}
	want.Auth = AuthConfig{Enable: true, IssuerURL: "https://sso.example.com/realms/main", ClientID: "heobot", TokenHeader: "X-Forwarded-Id-Token",
		IdentityClaims: []string{"preferred_username"}, AllowedGroups: []string{"sre", "mlops"}, GroupsClaim: "roles"}
	want.Chat = ChatConfig{MaxModelCalls: 40, MaxContextBytes: 2097152}
	want.Analyze = AnalyzeConfig{MaxModelCalls: 24, MaxContextBytes: 524288}
	if !reflect.DeepEqual(root, want) {
		t.Fatalf("loaded = %+v\nwant     %+v", root, want)
	}
}

// With no values at all the tools are off and the shipped persona is on.
func TestHelmChartSreextDefaults(t *testing.T) {
	requireChart(t)
	root := loadRendered(t, render(t))
	if root.Jira != (JiraConfig{}) || root.Argo != (ArgoConfig{}) {
		t.Fatalf("defaults enable a tool: %+v", root)
	}
	shipped, err := os.ReadFile(shippedPersona)
	if err != nil {
		t.Fatal(err)
	}
	p := root.Persona
	if !p.Enable || p.File != "persona/heobot.md" || p.Prompt != "" || p.Text != string(shipped) {
		t.Fatalf("persona = enable %v file %q prompt %q text %d bytes; want the shipped file", p.Enable, p.File, p.Prompt, len(p.Text))
	}
}

// Helm's default function treats false as empty, so a template written with it
// could never turn the persona off. This pins that enable=false is honored.
func TestHelmChartPersonaCanBeDisabled(t *testing.T) {
	requireChart(t)
	root := loadRendered(t, render(t, "--set", "sreext.persona.enable=false"))
	if root.Persona.Enable || root.Persona.Text != "" {
		t.Fatalf("persona = %+v; want it disabled", root.Persona)
	}
}

// Clearing the file with no inline text while leaving the persona on must fail
// at load, not quietly fall back to the default voice.
func TestHelmChartPersonaEnabledWithoutTextFailsToLoad(t *testing.T) {
	requireChart(t)
	docs := render(t, "--set", "sreext.persona.file=")
	for _, doc := range docs {
		if body, ok := doc.Data["sreext.yaml"]; ok {
			path := filepath.Join(t.TempDir(), "sreext.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadFrom(path); err == nil || !strings.Contains(err.Error(), "sreext.persona.enable") {
				t.Fatalf("err = %v; want an empty-persona error", err)
			}
			return
		}
	}
	t.Fatal("no sreext.yaml rendered")
}

// Leaving cloudId empty must render a config that reads the tenant id from the
// mounted Secret, so one Secret can carry both the token and the cloud id.
func TestHelmChartSreextCloudIDFromSecret(t *testing.T) {
	requireChart(t)
	docs := render(t, "-f", filepath.Join(chartDir, "tests", "22-sreext.yaml"), "--set", "sreext.jira.cloudId=")
	root := loadRendered(t, docs)
	if root.Jira.CloudID != "" || root.Jira.SecretDir != "/mnt/secrets/jira" {
		t.Fatalf("jira = %+v; want no static cloud id and the mounted secret directory", root.Jira)
	}
}

// The credential Secret must be mounted as a directory at the path the config
// points to. A subPath mount is never refreshed, so a rotated token would be
// missed until the pod restarts.
func TestHelmChartMountsJiraSecretAsDirectory(t *testing.T) {
	requireChart(t)
	docs := render(t, "-f", filepath.Join(chartDir, "tests", "22-sreext.yaml"))
	dep := deployment(t, docs)
	root := loadRendered(t, docs)

	foundVolume := false
	for _, volume := range dep.Spec.Template.Spec.Volumes {
		if volume.Name == "sreext-jira" {
			foundVolume = volume.Secret != nil && volume.Secret.SecretName == "jira-credential"
		}
	}
	if !foundVolume {
		t.Fatal("no Secret volume for the Jira credential")
	}
	foundMount, foundConfig := false, false
	for _, container := range dep.Spec.Template.Spec.Containers {
		for _, mount := range container.VolumeMounts {
			switch mount.Name {
			case "sreext-jira":
				foundMount = true
				if mount.MountPath != root.Jira.SecretDir {
					t.Errorf("secret mounted at %q but the config reads %q", mount.MountPath, root.Jira.SecretDir)
				}
				if mount.SubPath != "" {
					t.Error("the credential Secret must not be mounted with subPath")
				}
				if !mount.ReadOnly {
					t.Error("the credential mount must be read-only")
				}
			case "config-volume":
				if mount.SubPath == "sreext.yaml" {
					foundConfig = mount.MountPath == "/app/config/sreext.yaml"
				}
			}
		}
	}
	if !foundMount {
		t.Fatal("the Jira credential volume is not mounted")
	}
	if !foundConfig {
		t.Fatal("sreext.yaml is not mounted at /app/config/sreext.yaml, where the binary reads it")
	}
}

// projectedJiraFiles returns the Secret key -> file name mapping of the Jira
// credential volume.
func projectedJiraFiles(t *testing.T, docs []renderedDoc) map[string]string {
	t.Helper()
	for _, volume := range deployment(t, docs).Spec.Template.Spec.Volumes {
		if volume.Name == "sreext-jira" && volume.Secret != nil {
			files := map[string]string{}
			for _, item := range volume.Secret.Items {
				files[item.Key] = item.Path
			}
			return files
		}
	}
	t.Fatal("no Jira credential volume")
	return nil
}

// Only the files the loader reads may be projected, and under the exact names
// it reads them by: a shared Secret can also hold an OAuth client secret.
func TestHelmChartProjectsOnlyTheJiraKeysTheToolReads(t *testing.T) {
	requireChart(t)
	base := filepath.Join(chartDir, "tests", "22-sreext.yaml")
	cases := []struct {
		name string
		args []string
		want map[string]string
	}{
		{"cloud id from values", []string{"-f", base}, map[string]string{"access-token": "access-token"}},
		{"cloud id from the Secret", []string{"-f", base, "--set", "sreext.jira.cloudId="}, map[string]string{"access-token": "access-token", "cloud-id": "cloud-id"}},
		{"renamed keys", []string{"-f", base, "--set", "sreext.jira.cloudId=", "--set", "sreext.jira.accessTokenKey=JIRA_TOKEN", "--set", "sreext.jira.cloudIdKey=JIRA_CLOUD_ID"},
			map[string]string{"JIRA_TOKEN": "access-token", "JIRA_CLOUD_ID": "cloud-id"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := projectedJiraFiles(t, render(t, tc.args...))
			if len(got) != len(tc.want) {
				t.Fatalf("projected %v; want exactly %v", got, tc.want)
			}
			for key, path := range tc.want {
				if got[key] != path {
					t.Fatalf("projected %v; want %v", got, tc.want)
				}
			}
		})
	}
}

func TestHelmChartNoSecretVolumeWhenJiraIsOff(t *testing.T) {
	requireChart(t)
	dep := deployment(t, render(t))
	for _, volume := range dep.Spec.Template.Spec.Volumes {
		if volume.Name == "sreext-jira" {
			t.Fatal("a Jira credential volume was rendered although Jira is off")
		}
	}
}

// A persona is free text written by an operator. Whatever it contains, the
// rendered file must still load and carry the text unchanged.
func TestHelmChartPersonaSurvivesHostileText(t *testing.T) {
	requireChart(t)
	prompts := []string{
		`plain`,
		`quotes " and ' and backtick ` + "`",
		`colon: value, dash - and # not a comment`,
		`braces {{ .Values.x }} and ${NOT_EXPANDED_LITERAL_DOLLAR_LESS}`,
		"multi\nline\n\twith tab\n",
		`backslash \ and \n and \"`,
		`- leading dash`,
		`? leading question`,
		`yes`, `true`, `null`, `0x1F`, `1e3`,
		"한글 반말: 응 오키 엥 ㅋㅋㅋ",
		`] [ } { & * ! | > %`,
	}
	for _, prompt := range prompts {
		docs := render(t, "--set-string", "sreext.persona.prompt="+helmEscape(prompt))
		root := loadRendered(t, docs)
		// ${NAME} is an environment reference by design; everything else is literal.
		want := envReference.ReplaceAllString(prompt, "")
		if root.Persona.Prompt != want {
			t.Errorf("prompt %q came back as %q", prompt, root.Persona.Prompt)
		}
	}
}

// helmEscape protects characters that `--set-string` treats as syntax.
func helmEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `,`, `\,`, `=`, `\=`, `[`, `\[`, `]`, `\]`, `.`, `\.`).Replace(s)
}

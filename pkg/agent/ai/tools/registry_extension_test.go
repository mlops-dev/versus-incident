package tools

import (
	"errors"
	"slices"
	"testing"
)

// restoreRegistry puts the package-level catalog back after a test mutates it.
func restoreRegistry(t *testing.T) {
	t.Helper()
	savedCatalog, savedToolsets := catalog, toolsets
	t.Cleanup(func() { catalog, toolsets = savedCatalog, savedToolsets })
}

func extensionTool(name string) Metadata {
	return Metadata{Group: GroupCommon, Name: name, DisplayName: name, Description: "test tool", Requirement: Requirement{Kind: RequirementNone}}
}

func extensionCard(id string, tools ...string) ToolsetMetadata {
	return ToolsetMetadata{ID: id, Section: SectionConnector, DisplayName: id, Description: "test card", IconKey: "x", ToolNames: tools, Requirement: Requirement{Kind: RequirementNone}, Visibility: VisibilityAlways}
}

func TestRegisterExtensionAddsToolAndCard(t *testing.T) {
	restoreRegistry(t)
	if err := RegisterExtension([]Metadata{extensionTool("ext_a"), extensionTool("ext_b")}, []ToolsetMetadata{extensionCard("ext", "ext_a", "ext_b")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := Lookup("ext_a"); !ok {
		t.Fatal("registered tool is not in the catalog")
	}
	owner, ok := toolsetByChild("ext_b")
	if !ok || owner.ID != "ext" {
		t.Fatalf("owner = %+v, %v; want the ext card", owner, ok)
	}
	var cardIDs []string
	for _, card := range Toolsets() {
		cardIDs = append(cardIDs, card.ID)
	}
	if !slices.Contains(cardIDs, "ext") {
		t.Fatalf("Toolsets() = %v; want it to include the extension card", cardIDs)
	}
}

// The settings filter is what rejects a tool missing from the catalog; a
// registered tool must pass it, which is the property agent construction needs.
func TestRegisteredToolPassesSettingsFilter(t *testing.T) {
	restoreRegistry(t)
	if err := RegisterExtension([]Metadata{extensionTool("ext_a")}, []ToolsetMetadata{extensionCard("ext", "ext_a")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := metadataByName()["ext_a"]; !ok {
		t.Fatal("filter lookup cannot see the registered tool")
	}
}

func TestRegisterExtensionRejectsInvalidInput(t *testing.T) {
	existing := catalog[0].Name
	existingCard := toolsets[0].ID
	cases := []struct {
		name     string
		metadata []Metadata
		cards    []ToolsetMetadata
	}{
		{"empty name", []Metadata{extensionTool("")}, nil},
		{"versus group", []Metadata{{Group: GroupVersus, Name: "ext_v", Requirement: Requirement{Kind: RequirementNone}}}, nil},
		{"name already in catalog", []Metadata{extensionTool(existing)}, []ToolsetMetadata{extensionCard("ext", existing)}},
		{"name listed twice", []Metadata{extensionTool("ext_a"), extensionTool("ext_a")}, []ToolsetMetadata{extensionCard("ext", "ext_a")}},
		{"card id already exists", []Metadata{extensionTool("ext_a")}, []ToolsetMetadata{extensionCard(existingCard, "ext_a")}},
		{"card id repeated", []Metadata{extensionTool("ext_a"), extensionTool("ext_b")}, []ToolsetMetadata{extensionCard("ext", "ext_a"), extensionCard("ext", "ext_b")}},
		{"tool without a card", []Metadata{extensionTool("ext_orphan")}, nil},
		{"card names an unknown tool", nil, []ToolsetMetadata{extensionCard("ext", "does_not_exist")}},
		{"tool claimed by a built-in card", []Metadata{extensionTool("ext_a")}, []ToolsetMetadata{extensionCard("ext", "ext_a", toolsets[0].ToolNames[0])}},
		{"card missing display name", []Metadata{extensionTool("ext_a")}, []ToolsetMetadata{{ID: "ext", Section: SectionConnector, Description: "d", IconKey: "x", ToolNames: []string{"ext_a"}, Visibility: VisibilityAlways}}},
		{"card not always visible", []Metadata{extensionTool("ext_a")}, []ToolsetMetadata{{ID: "ext", Section: SectionConnector, DisplayName: "e", Description: "d", IconKey: "x", ToolNames: []string{"ext_a"}, Visibility: VisibilityInternal}}},
		{"unsafe docs url", []Metadata{{Group: GroupCommon, Name: "ext_a", DocsURL: "http://evil.example", Requirement: Requirement{Kind: RequirementNone}}}, []ToolsetMetadata{extensionCard("ext", "ext_a")}},
		{"unsafe ui path", []Metadata{{Group: GroupCommon, Name: "ext_a", UIPath: "//evil.example", Requirement: Requirement{Kind: RequirementNone}}}, []ToolsetMetadata{extensionCard("ext", "ext_a")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restoreRegistry(t)
			beforeCatalog, beforeToolsets := len(catalog), len(toolsets)
			if err := RegisterExtension(tc.metadata, tc.cards); err == nil {
				t.Fatal("want an error")
			}
			if len(catalog) != beforeCatalog || len(toolsets) != beforeToolsets {
				t.Fatalf("a rejected registration changed the catalog: %d->%d tools, %d->%d cards", beforeCatalog, len(catalog), beforeToolsets, len(toolsets))
			}
			if err := validateToolsetCatalog(); err != nil {
				t.Fatalf("catalog invalid after a rejected registration: %v", err)
			}
		})
	}
}

func TestRegisterExtensionRejectionWrapsCatalogDrift(t *testing.T) {
	restoreRegistry(t)
	err := RegisterExtension([]Metadata{extensionTool("ext_orphan")}, nil)
	if !errors.Is(err, ErrCatalogDrift) {
		t.Fatalf("err = %v; want ErrCatalogDrift for a tool no card owns", err)
	}
}

func TestRegisterExtensionTwiceIsRejected(t *testing.T) {
	restoreRegistry(t)
	metadata, cards := []Metadata{extensionTool("ext_a")}, []ToolsetMetadata{extensionCard("ext", "ext_a")}
	if err := RegisterExtension(metadata, cards); err != nil {
		t.Fatal(err)
	}
	if err := RegisterExtension(metadata, cards); err == nil {
		t.Fatal("registering the same extension twice must fail")
	}
}

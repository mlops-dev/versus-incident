package tools

import (
	"fmt"
	"sync"
)

var extensionMu sync.Mutex

// RegisterExtension adds catalog records and operator cards for tools that an
// external module contributes at runtime. The settings filter rejects any
// runtime tool that has no catalog record, and agent construction stops when
// the filter fails, so a contributed tool must be registered here before the
// agent is built or it disables the AI agents altogether.
//
// Call it from package initialization: the catalog is read without locking
// everywhere else, so it must not change once the agent is running. The same
// invariants the built-in catalog is checked against apply here, and a failed
// registration leaves the catalog exactly as it was.
func RegisterExtension(metadata []Metadata, cards []ToolsetMetadata) error {
	extensionMu.Lock()
	defer extensionMu.Unlock()

	known := metadataByName()
	added := make(map[string]struct{}, len(metadata))
	for _, entry := range metadata {
		if entry.Name == "" {
			return fmt.Errorf("tools: extension tool has no name")
		}
		if entry.Group == GroupVersus {
			// Versus-group tools are exempt from toolset ownership; an
			// extension tool must be owned by a card so it can be toggled.
			return fmt.Errorf("tools: extension tool %s cannot join the %s group", entry.Name, GroupVersus)
		}
		if _, exists := known[entry.Name]; exists {
			return fmt.Errorf("tools: extension tool %s is already in the catalog", entry.Name)
		}
		if _, duplicate := added[entry.Name]; duplicate {
			return fmt.Errorf("tools: extension tool %s is listed twice", entry.Name)
		}
		if safeDocsURL(entry.DocsURL) != entry.DocsURL || safeUIPath(entry.UIPath) != entry.UIPath {
			return fmt.Errorf("tools: extension tool %s has an invalid catalog destination", entry.Name)
		}
		added[entry.Name] = struct{}{}
	}
	existingCards := make(map[string]struct{}, len(toolsets))
	for _, card := range toolsets {
		existingCards[card.ID] = struct{}{}
	}
	for _, card := range cards {
		if _, exists := existingCards[card.ID]; exists {
			return fmt.Errorf("tools: extension toolset %s already exists", card.ID)
		}
		existingCards[card.ID] = struct{}{}
	}

	previousCatalog, previousToolsets := catalog, toolsets
	catalog = append(append([]Metadata(nil), catalog...), metadata...)
	toolsets = append(append([]ToolsetMetadata(nil), toolsets...), cards...)
	if err := validateToolsetCatalog(); err != nil {
		catalog, toolsets = previousCatalog, previousToolsets
		return err
	}
	return nil
}

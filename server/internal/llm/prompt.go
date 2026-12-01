package llm

import (
	"embed"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
)

// Prompts live in prompts/<name>.v<version>.md and are embedded in the
// binary. A changed prompt gets a new file (and version) instead of editing
// the old one, so llm_calls rows stay comparable.
//
//go:embed prompts/*.md
var promptFiles embed.FS

// Prompt is a versioned system prompt.
type Prompt struct {
	Name    string
	Version int
	System  string
}

var promptFile = regexp.MustCompile(`^([a-z0-9_]+)\.v([1-9][0-9]*)\.md$`)

// LoadPrompt reads one embedded prompt.
func LoadPrompt(name string, version int) (Prompt, error) {
	return loadPrompt(promptFiles, name, version)
}

// MustPrompt is LoadPrompt for package-level prompts; it panics when missing.
func MustPrompt(name string, version int) Prompt {
	p, err := LoadPrompt(name, version)
	if err != nil {
		panic(err)
	}
	return p
}

func loadPrompt(files fs.FS, name string, version int) (Prompt, error) {
	file := name + ".v" + strconv.Itoa(version) + ".md"
	if !promptFile.MatchString(file) {
		return Prompt{}, fmt.Errorf("prompt %q v%d: bad name or version", name, version)
	}
	raw, err := fs.ReadFile(files, "prompts/"+file)
	if err != nil {
		return Prompt{}, fmt.Errorf("prompt %s: %w", file, err)
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return Prompt{}, fmt.Errorf("prompt %s is empty", file)
	}
	return Prompt{Name: name, Version: version, System: text}, nil
}

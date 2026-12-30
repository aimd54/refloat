// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package runbook

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	htmltemplate "html/template"
	"os"
	"path/filepath"
	"text/template"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

const (
	templateName     = "runbook.md.tmpl"
	htmlTemplateName = "runbook.html.tmpl"
)

// loadTemplate prefers a user-supplied template at
// <data>/templates/runbook.md.tmpl over the embedded default, so the
// document can be reshaped without rebuilding the binary.
func (gen *Generator) loadTemplate() (*template.Template, error) {
	if gen.dataDir != "" {
		userPath := filepath.Join(gen.dataDir, "templates", templateName)
		if raw, err := os.ReadFile(userPath); err == nil {
			return template.New(templateName).Parse(string(raw))
		}
	}
	raw, err := templateFS.ReadFile("templates/" + templateName)
	if err != nil {
		return nil, err
	}
	return template.New(templateName).Parse(string(raw))
}

// loadHTMLTemplate prefers a user-supplied template at
// <data>/templates/runbook.html.tmpl over the embedded default.
func (gen *Generator) loadHTMLTemplate() (*htmltemplate.Template, error) {
	if gen.dataDir != "" {
		userPath := filepath.Join(gen.dataDir, "templates", htmlTemplateName)
		if raw, err := os.ReadFile(userPath); err == nil {
			return htmltemplate.New(htmlTemplateName).Parse(string(raw))
		}
	}
	raw, err := templateFS.ReadFile("templates/" + htmlTemplateName)
	if err != nil {
		return nil, err
	}
	return htmltemplate.New(htmlTemplateName).Parse(string(raw))
}

// RenderHTML produces the self-contained, print-ready HTML document: the
// same content as the Markdown, styled for the browser and for "Save as
// PDF" (no headless browser required). html/template escapes every
// interpolated value, so lab-derived strings can't inject markup.
func (gen *Generator) RenderHTML(doc *Doc) ([]byte, error) {
	tmpl, err := gen.loadHTMLTemplate()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Render produces the canonical Markdown document.
func (gen *Generator) Render(doc *Doc) ([]byte, error) {
	tmpl, err := gen.loadTemplate()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// graphJSON is the machine-readable companion export: the raw entity
// graph, so the runbook's claims can be re-derived without Refloat.
func (gen *Generator) graphJSON(doc *Doc) ([]byte, error) {
	nodes, err := gen.g.Nodes(store.EntityFilter{})
	if err != nil {
		return nil, err
	}
	edges, err := gen.g.Edges(store.EdgeFilter{})
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(map[string]any{
		"generated_at": doc.GeneratedAt,
		"graph_hash":   doc.GraphHash,
		"nodes":        nodes,
		"edges":        edges,
	}, "", "  ")
}

// Export generates, renders, and persists a runbook under
// <data>/exports/<id>/ (runbook.md + graph.json), recording the export
// with the graph hash it was built from so staleness is detectable.
func (gen *Generator) Export(now time.Time) (store.RunbookExport, error) {
	doc, err := gen.Generate(now)
	if err != nil {
		return store.RunbookExport{}, err
	}
	md, err := gen.Render(doc)
	if err != nil {
		return store.RunbookExport{}, err
	}
	html, err := gen.RenderHTML(doc)
	if err != nil {
		return store.RunbookExport{}, err
	}
	gj, err := gen.graphJSON(doc)
	if err != nil {
		return store.RunbookExport{}, err
	}

	id := store.NewID()
	dir := filepath.Join(gen.dataDir, "exports", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return store.RunbookExport{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "runbook.md"), md, 0o644); err != nil {
		return store.RunbookExport{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "runbook.html"), html, 0o644); err != nil {
		return store.RunbookExport{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "graph.json"), gj, 0o644); err != nil {
		return store.RunbookExport{}, err
	}

	exp, err := gen.st.CreateRunbookExportWithID(id, "markdown", dir, doc.GraphHash)
	if err != nil {
		os.RemoveAll(dir)
		return store.RunbookExport{}, fmt.Errorf("record export: %w", err)
	}
	return exp, nil
}

package apiref

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Markdown renders the reference page of the book.
func Markdown(ops []Operation) []byte {
	var b bytes.Buffer
	b.WriteString(`# API Reference

<!-- Generated from the panel router by core/internal/api/apiref. Do not edit;
run make apiref in core/ after changing a route. -->

This page lists the panel API routes, including optional agent downloads
and installation. Routes are grouped by who may call them. The same data
is published as an OpenAPI 3.1 document,
[openapi.json](api/openapi.json), which loads into Swagger UI, Redoc or a
client generator.

Most routes use JSON. File transfers, mail configuration and installer
downloads use other formats. Health and info return plain JSON objects.
In the usual JSON envelope, ` + "`data`" + ` holds the result, ` + "`error`" + ` a stable error
code, ` + "`detail`" + ` an optional human-readable reason and ` + "`meta`" + ` the paging of a
list (` + "`page`" + `, ` + "`per_page`" + `, ` + "`total`" + `).

Only the account routes accept API tokens (` + "`phpt_`" + `). A token passes a route
when it holds any one of the scopes listed for it. ` + "`*`" + ` passes every route a
token may call. Routes marked "session only" refuse every token. A scope
such as ` + "`dns:domain:{domainID}`" + ` must name the domain in the URL, and
` + "`dns:domain:<id>`" + ` stands for any one domain. The zone list only includes
domains the caller can read. See [Security](security.md#api-tokens)
for scope and IP restrictions. In OpenAPI, ` + "`x-token-scopes`" + `
lists these alternatives. An empty list means session only.
`)
	for _, s := range Surfaces {
		var rows []Operation
		for _, op := range ops {
			if op.Surface == s {
				rows = append(rows, op)
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\nCaller: %s. Authentication: %s.\n\n", s.Name, s.Caller, strings.TrimSuffix(s.Auth, "."))
		if s.TokenScopes {
			b.WriteString("| Method | Path | Token scopes | Summary |\n|---|---|---|---|\n")
		} else {
			b.WriteString("| Method | Path | Summary |\n|---|---|---|\n")
		}
		for _, op := range rows {
			fmt.Fprintf(&b, "| %s | `%s` |", op.Method, strings.ReplaceAll(op.Path, "|", `\|`))
			if s.TokenScopes {
				fmt.Fprintf(&b, " %s |", scopeCell(op.Scopes))
			}
			fmt.Fprintf(&b, " %s |\n", cell(op.Summary))
		}
	}
	return b.Bytes()
}

func scopeCell(scopes []string) string {
	if scopes == nil {
		return "session only"
	}
	quoted := make([]string, len(scopes))
	for i, s := range scopes {
		quoted[i] = "`" + s + "`"
	}
	return strings.Join(quoted, ", ")
}

var cellEscaper = strings.NewReplacer("|", `\|`, "<", "&lt;", ">", "&gt;", "\n", " ")

func cell(text string) string {
	if text == "" {
		return "-"
	}
	return cellEscaper.Replace(text)
}

// OpenAPI renders the operations as an OpenAPI 3.1 document.
func OpenAPI(ops []Operation) ([]byte, error) {
	paths := map[string]map[string]any{}
	// OpenAPI considers paths differing only in parameter names identical.
	templates := map[string]string{}
	bindings := map[string]string{}
	for _, op := range ops {
		path := openAPIPath(op.Path)
		if strings.Contains(path, "*") || !slices.Contains(methodOrder, op.Method) {
			return nil, fmt.Errorf("unsupported OpenAPI route: %s %s", op.Method, op.Path)
		}
		template := pathParam.ReplaceAllString(path, "{}")
		if other, ok := templates[template]; ok && other != path {
			return nil, fmt.Errorf("conflicting OpenAPI templates: %s and %s", other, op.Path)
		}
		templates[template] = path
		key := op.Method + " " + path
		if other, ok := bindings[key]; ok {
			return nil, fmt.Errorf("duplicate OpenAPI operation %s: %s and %s", key, other, op.Path)
		}
		bindings[key] = op.Path
		item := paths[path]
		if item == nil {
			item = map[string]any{}
			paths[path] = item
		}
		operation := map[string]any{
			"tags":      []string{op.Surface.Name},
			"responses": map[string]any{"default": map[string]any{"description": "Response format depends on the operation."}},
			"security":  security(op),
		}
		if op.Summary != "" {
			operation["summary"] = op.Summary
		}
		if len(op.Surface.Roles) > 0 {
			operation["x-roles"] = op.Surface.Roles
		}
		if op.Surface.TokenScopes {
			operation["x-token-scopes"] = append([]string{}, op.Scopes...)
		}
		if names := pathParams(path); len(names) > 0 {
			params := make([]map[string]any, len(names))
			for i, name := range names {
				params[i] = map[string]any{"name": name, "in": "path", "required": true, "schema": map[string]string{"type": "string"}}
			}
			operation["parameters"] = params
		}
		item[strings.ToLower(op.Method)] = operation
	}

	tags := make([]map[string]string, 0, len(Surfaces))
	for _, s := range Surfaces {
		tags = append(tags, map[string]string{"name": s.Name, "description": "Caller: " + s.Caller + ". Authentication: " + strings.TrimSuffix(s.Auth, ".") + "."})
	}
	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "PH Panel API",
			"version": "main",
			"license": map[string]string{"name": "AGPL-3.0-or-later", "identifier": "AGPL-3.0-or-later"},
			"description": "Generated from the panel router of the source it was published from. " +
				"Request and response bodies are not specified. Most JSON responses use the Envelope schema.",
		},
		"servers": []map[string]any{{
			"url":         "https://{panel}",
			"description": "The panel's account or admin origin.",
			"variables":   map[string]any{"panel": map[string]string{"default": "panel.example.com"}},
		}},
		"tags":  tags,
		"paths": paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"BearerJWT":         map[string]string{"type": "http", "scheme": "bearer", "bearerFormat": "JWT", "description": "Session access token from /api/auth/login."},
				"APIToken":          map[string]string{"type": "http", "scheme": "bearer", "description": "Account API token (phpt_). Any one scope in x-token-scopes admits the operation. An empty list means session only."},
				"ServiceCredential": map[string]string{"type": "http", "scheme": "bearer", "description": "Billing service credential (phsv_)."},
				"DeployTicket":      map[string]string{"type": "http", "scheme": "bearer", "description": "Static site deploy ticket (phsd_)."},
				"ServiceToken":      map[string]string{"type": "http", "scheme": "bearer", "description": "Shared token of panel services."},
				"BootstrapToken":    map[string]string{"type": "apiKey", "in": "query", "name": "token", "description": "Node bootstrap token. The token remains valid until bootstrap or expiry."},
				"CSMSignature":      map[string]string{"type": "apiKey", "in": "header", "name": "X-CSM-Signature", "description": "sha256=<hex HMAC-SHA256 of the request body> with the node's webhook secret for findings or verdict secret for verdicts."},
			},
			"schemas": map[string]any{
				"Envelope": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"data":   map[string]string{"description": "The result."},
						"error":  map[string]string{"type": "string", "description": "Stable error code."},
						"detail": map[string]string{"type": "string", "description": "Optional human-readable reason."},
						"meta": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"page":     map[string]string{"type": "integer"},
								"per_page": map[string]string{"type": "integer"},
								"total":    map[string]string{"type": "integer"},
							},
						},
					},
				},
			},
		},
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding OpenAPI document: %w", err)
	}
	return append(out, '\n'), nil
}

func security(op Operation) []map[string][]string {
	if op.Surface.Scheme == "" {
		return []map[string][]string{}
	}
	reqs := []map[string][]string{{op.Surface.Scheme: {}}}
	if op.Surface.TokenScopes && op.Scopes != nil {
		reqs = append(reqs, map[string][]string{"APIToken": {}})
	}
	return reqs
}

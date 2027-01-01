//go:build !no_mcp

package plugins

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// object rejects JSON null as well as arrays/scalars. Go's ordinary Unmarshal
// accepts null for many fields, which is not sufficient for this specification.
func object(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	return fields, nil
}

func decodeField(data json.RawMessage, dest any) error {
	if string(data) == "null" {
		return fmt.Errorf("null is not allowed")
	}
	return json.Unmarshal(data, dest)
}

func ValidName(name string) bool {
	if len(name) < 1 || len(name) > 64 || strings.Contains(name, "--") || strings.Contains(name, "..") {
		return false
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	if !alnum(name[0]) || !alnum(name[len(name)-1]) {
		return false
	}
	for i := range name {
		if !alnum(name[i]) && name[i] != '-' && name[i] != '.' {
			return false
		}
	}
	return true
}

func sortedKeys[T any](m map[string]T) []string {
	return slices.Sorted(maps.Keys(m))
}

// ParseManifest implements the official schemas (1.0.0 and 1.1.0) plus the
// normative non-fatal exceptions in sections 5.2 and 8.1. It never fetches a
// schema over the network. Behavior that the 1.1.0 release tightened
// (non-object manifest extensions) follows the version declared by the
// manifest itself, so existing 1.0.0 packages keep loading unchanged.
func ParseManifest(data []byte) (PluginManifest, []Diagnostic, error) {
	var manifest PluginManifest
	fields, err := object(data)
	if err != nil {
		return manifest, nil, err
	}
	var diagnostics []Diagnostic

	rawSchema, ok := fields["$schema"]
	if !ok {
		return manifest, diagnostics, fmt.Errorf("missing or unsupported $schema %q", "")
	}
	if err := decodeField(rawSchema, &manifest.Schema); err != nil {
		return manifest, diagnostics, fmt.Errorf("$schema: %w", err)
	}
	version, supported := PluginSchemaVersion(manifest.Schema)
	if !supported {
		return manifest, diagnostics, fmt.Errorf("missing or unsupported $schema %q", manifest.Schema)
	}
	is11 := version == SpecVersion110

	stringsByName := map[string]*string{
		"name": &manifest.Name, "version": &manifest.Version,
		"description": &manifest.Description, "homepage": &manifest.Homepage,
		"repository": &manifest.Repository, "license": &manifest.License,
	}
	if is11 {
		stringsByName["displayName"] = &manifest.DisplayName
		stringsByName["privacyPolicyUrl"] = &manifest.PrivacyPolicyURL
		stringsByName["termsOfServiceUrl"] = &manifest.TermsOfServiceURL
	}
	for _, key := range sortedKeys(fields) {
		if key == "$schema" {
			continue
		}
		raw := fields[key]
		if target, ok := stringsByName[key]; ok {
			if err := decodeField(raw, target); err != nil {
				return manifest, diagnostics, fmt.Errorf("%s: %w", key, err)
			}
			continue
		}
		switch key {
		case "author":
			author, err := object(raw)
			if err != nil {
				return manifest, diagnostics, fmt.Errorf("author: %w", err)
			}
			manifest.Author = &Author{}
			for name, value := range author {
				targets := map[string]*string{
					"name":  &manifest.Author.Name,
					"email": &manifest.Author.Email,
					"url":   &manifest.Author.URL,
				}
				target, ok := targets[name]
				if !ok {
					return manifest, diagnostics, fmt.Errorf("unknown author field %q", name)
				}
				if err := decodeField(value, target); err != nil {
					return manifest, diagnostics, fmt.Errorf("author.%s: %w", name, err)
				}
			}
		case "keywords":
			var values []json.RawMessage
			if err := decodeField(raw, &values); err != nil {
				return manifest, diagnostics, fmt.Errorf("keywords: %w", err)
			}
			for _, value := range values {
				var keyword string
				if err := decodeField(value, &keyword); err != nil {
					return manifest, diagnostics, fmt.Errorf("keyword: %w", err)
				}
				manifest.Keywords = append(manifest.Keywords, keyword)
			}
		case "extensions":
			if is11 {
				extensions, err := parseExtensionsField(raw)
				if err != nil {
					return manifest, diagnostics, fmt.Errorf("extensions: %w", err)
				}
				manifest.Extensions = keepImplementedExtensions(extensions)
				continue
			}
			extensions, err := object(raw)
			if err != nil {
				diagnostics = append(
					diagnostics,
					Diagnostic{Component: "manifest", Message: "ignored non-object extensions"},
				)
				continue
			}
			manifest.Extensions = keepImplementedExtensions(extensions)
		default:
			diagnostics = append(
				diagnostics,
				Diagnostic{Component: "manifest", Message: fmt.Sprintf("ignored unknown field %q", key)},
			)
		}
	}
	if !ValidName(manifest.Name) {
		return manifest, diagnostics, fmt.Errorf("invalid plugin name %q", manifest.Name)
	}
	return manifest, diagnostics, nil
}

// parseExtensionsField validates an Agent Plugins extensions field: it must be
// an object whose namespace values are objects. Clients ignore the contents of
// namespaces they do not implement, but the outer shape is part of the schema.
func parseExtensionsField(data []byte) (map[string]json.RawMessage, error) {
	extensions, err := object(data)
	if err != nil {
		return nil, err
	}
	for _, namespace := range sortedKeys(extensions) {
		if _, err := object(extensions[namespace]); err != nil {
			return nil, fmt.Errorf("%s: %w", namespace, err)
		}
	}
	return extensions, nil
}

// validateExtensionsField checks the schema shape without retaining extension
// payloads that this client does not implement.
func validateExtensionsField(data []byte) error {
	_, err := parseExtensionsField(data)
	return err
}

// keepImplementedExtensions discards namespaces this client does not consume:
// the specification requires ignoring their contents.
func keepImplementedExtensions(extensions map[string]json.RawMessage) map[string]json.RawMessage {
	raw, ok := extensions[ExtensionNamespace]
	if !ok {
		return nil
	}
	return map[string]json.RawMessage{ExtensionNamespace: raw}
}

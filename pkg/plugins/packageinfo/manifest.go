package packageinfo

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/plugins/internal/pluginjson"
)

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

// ParseManifest implements the official schema plus the normative non-fatal
// exceptions in sections 5.2 and 8.1. It never fetches a schema over the network.
func ParseManifest(data []byte) (PluginManifest, []Diagnostic, error) {
	var manifest PluginManifest
	fields, err := pluginjson.Object(data)
	if err != nil {
		return manifest, nil, err
	}
	var diagnostics []Diagnostic
	stringsByName := map[string]*string{
		"$schema": &manifest.Schema, "name": &manifest.Name, "version": &manifest.Version,
		"description": &manifest.Description, "homepage": &manifest.Homepage,
		"repository": &manifest.Repository, "license": &manifest.License,
	}
	for _, key := range pluginjson.SortedKeys(fields) {
		raw := fields[key]
		if target, ok := stringsByName[key]; ok {
			if err := pluginjson.DecodeField(raw, target); err != nil {
				return manifest, diagnostics, fmt.Errorf("%s: %w", key, err)
			}
			continue
		}
		switch key {
		case "author":
			author, err := pluginjson.Object(raw)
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
				if err := pluginjson.DecodeField(value, target); err != nil {
					return manifest, diagnostics, fmt.Errorf("author.%s: %w", name, err)
				}
			}
		case "keywords":
			var values []json.RawMessage
			if err := pluginjson.DecodeField(raw, &values); err != nil {
				return manifest, diagnostics, fmt.Errorf("keywords: %w", err)
			}
			for _, value := range values {
				var keyword string
				if err := pluginjson.DecodeField(value, &keyword); err != nil {
					return manifest, diagnostics, fmt.Errorf("keyword: %w", err)
				}
				manifest.Keywords = append(manifest.Keywords, keyword)
			}
		case "extensions":
			extensions, err := pluginjson.Object(raw)
			if err != nil {
				diagnostics = append(
					diagnostics,
					Diagnostic{Component: "manifest", Message: "ignored non-object extensions"},
				)
			} else {
				manifest.Extensions = extensions
			}
		default:
			diagnostics = append(
				diagnostics,
				Diagnostic{Component: "manifest", Message: fmt.Sprintf("ignored unknown field %q", key)},
			)
		}
	}
	if manifest.Schema != ManifestSchema {
		return manifest, diagnostics, fmt.Errorf("missing or unsupported $schema %q", manifest.Schema)
	}
	if !ValidName(manifest.Name) {
		return manifest, diagnostics, fmt.Errorf("invalid plugin name %q", manifest.Name)
	}
	return manifest, diagnostics, nil
}

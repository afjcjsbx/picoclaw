//go:build !no_mcp

package plugins

import (
	"encoding/binary"
	"encoding/xml"
	"image"
	_ "image/gif"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxIconBytes bounds icon validation reads. Portable icons are small assets,
// and a candidate larger than this is not safely usable as an icon.
const maxIconBytes = 8 << 20

// iconFormatPreference lists the image formats PicoClaw can present as a
// portable plugin icon, ordered so clients that render one icon prefer the
// format with guaranteed support. PNG is the format required by Agent Plugins
// 1.1.0; SVG, WebP and GIF are optional extra candidates.
var iconFormatPreference = []string{"png", "svg", "webp", "gif"}

func recognizedIconFormat(ext string) bool {
	return slices.Contains(iconFormatPreference, ext)
}

// DiscoverIcon returns the absolute path of the best usable portable plugin
// icon for the package at root, or "" when the package provides none.
//
// Per Agent Plugins 1.1.0 §4.3.1, candidates are regular files directly in the
// top-level assets/ directory whose lowercase filename is exactly "icon"
// followed by one recognized image extension. Unreadable, undecodable or
// escaping paths are ignored without invalidating the plugin, and an unusable
// preferred candidate falls through to the next usable format.
func DiscoverIcon(root string) string {
	canonical, err := canonicalRoot(root)
	if err != nil {
		return ""
	}
	assets, err := ResolvePath(canonical, "assets")
	if err != nil {
		return ""
	}
	info, err := os.Stat(assets)
	if err != nil || !info.IsDir() {
		return ""
	}
	entries, err := os.ReadDir(assets)
	if err != nil {
		return ""
	}
	found := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if name != strings.ToLower(name) || !strings.HasPrefix(name, "icon.") {
			continue
		}
		ext := strings.TrimPrefix(name, "icon.")
		if ext == "" || strings.Contains(ext, ".") || !recognizedIconFormat(ext) {
			continue
		}
		if !entry.Type().IsRegular() {
			// A symlink to a regular file inside the package root remains a
			// candidate after containment resolution below.
			if entry.Type()&os.ModeSymlink == 0 {
				continue
			}
		}
		resolved, err := ResolvePath(canonical, filepath.Join("assets", name))
		if err != nil {
			continue
		}
		stat, err := os.Stat(resolved)
		if err != nil || !stat.Mode().IsRegular() || stat.Size() > maxIconBytes {
			continue
		}
		if !usableIconCandidate(resolved, ext) {
			continue
		}
		found[ext] = resolved
	}
	for _, ext := range iconFormatPreference {
		if path, ok := found[ext]; ok {
			return path
		}
	}
	return ""
}

// usableIconCandidate reads and validates a candidate so a corrupt or
// unreadable file is ignored instead of suppressing a working fallback.
func usableIconCandidate(path, ext string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	switch ext {
	case "png", "gif":
		return validRasterIcon(file)
	case "svg":
		return validSVGIcon(file)
	case "webp":
		return validWebPIcon(file)
	default:
		return false
	}
}

func validRasterIcon(file *os.File) bool {
	config, _, err := image.DecodeConfig(file)
	if err != nil {
		return false
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 8192 || config.Height > 8192 {
		return false
	}
	if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
		return false
	}
	_, _, err = image.Decode(file)
	return err == nil
}

func validSVGIcon(file *os.File) bool {
	decoder := xml.NewDecoder(io.LimitReader(file, maxIconBytes))
	rootSeen := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		name := strings.ToLower(start.Name.Local)
		if !rootSeen {
			if name != "svg" {
				return false
			}
			rootSeen = true
		} else if name == "script" || name == "foreignobject" {
			return false
		}
		for _, attr := range start.Attr {
			attrName := strings.ToLower(attr.Name.Local)
			if strings.HasPrefix(attrName, "on") ||
				strings.Contains(strings.ToLower(attr.Value), "javascript:") {
				return false
			}
		}
	}
	return rootSeen
}

func validWebPIcon(file *os.File) bool {
	data, err := io.ReadAll(io.LimitReader(file, maxIconBytes+1))
	if err != nil || len(data) > maxIconBytes || len(data) < 12 {
		return false
	}
	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	if int(binary.LittleEndian.Uint32(data[4:8])) != len(data)-8 {
		return false
	}
	offset := 12
	imageChunk := false
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		chunkSize := uint64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if chunkSize > uint64(len(data)-offset) {
			return false
		}
		if chunkID == "VP8 " || chunkID == "VP8L" || chunkID == "VP8X" {
			imageChunk = true
		}
		offset += int(chunkSize)
		if chunkSize%2 == 1 && offset < len(data) {
			offset++
		}
	}
	return imageChunk && offset == len(data)
}

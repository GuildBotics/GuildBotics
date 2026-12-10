package base

import (
	"io/fs"
	"strings"
	"sync"

	"guildbotics"

	"go.yaml.in/yaml/v3"
)

// The sentences people read come from the locale files the Python version
// reads too (guildbotics/templates/locales): a key "a.b.c" is "c" in the file
// "a/b.<language>.yml", under the language's own key, falling back to English
// and then to the key itself.

const localeRoot = "guildbotics/templates/locales"

// Language is the locale a request or a person asked for: "ja" or "en".
func Language(asked string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(asked)), "ja") {
		return "ja"
	}
	return "en"
}

// T is the sentence of key in language, with each "%{name}" and "{name}"
// replaced by its value. Params are name, value pairs.
func T(language, key string, params ...string) string {
	text, found := lookup(language, key)
	if !found {
		text, found = lookup("en", key)
	}
	if !found {
		text = key
	}
	for i := 0; i+1 < len(params); i += 2 {
		text = strings.ReplaceAll(text, "%{"+params[i]+"}", params[i+1])
		text = strings.ReplaceAll(text, "{"+params[i]+"}", params[i+1])
	}
	return text
}

var locales sync.Map // file path → *yaml.Node, or nil when unreadable

func localeFile(path string) *yaml.Node {
	if node, ok := locales.Load(path); ok {
		return node.(*yaml.Node)
	}
	var node *yaml.Node
	if data, err := fs.ReadFile(guildbotics.Assets, path); err == nil {
		var document yaml.Node
		if yaml.Unmarshal(data, &document) == nil && len(document.Content) == 1 {
			node = document.Content[0]
		}
	}
	locales.Store(path, node)
	return node
}

// lookup tries the longest namespace prefix of key that names a file.
func lookup(language, key string) (string, bool) {
	parts := strings.Split(key, ".")
	for n := len(parts) - 1; n >= 1; n-- {
		node := localeFile(localeRoot + "/" + strings.Join(parts[:n], "/") + "." + language + ".yml")
		if node == nil {
			continue
		}
		node = child(node, language)
		for _, part := range parts[n:] {
			node = child(node, part)
		}
		if node == nil || node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
			return "", false
		}
		return node.Value, true
	}
	return "", false
}

func child(node *yaml.Node, name string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == name {
			return node.Content[i+1]
		}
	}
	return nil
}

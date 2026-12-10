package commands

import (
	"strconv"

	"go.yaml.in/yaml/v3"
)

// yaml11Booleans are the plain scalars PyYAML's YAML 1.1 resolver reads as
// booleans, as gb-config's yaml.rs resolves them; YAML 1.2 reads yes, no, on
// and off as text.
var yaml11Booleans = map[string]bool{
	"yes": true, "Yes": true, "YES": true, "true": true, "True": true, "TRUE": true, "on": true, "On": true, "ON": true,
	"no": false, "No": false, "NO": false, "false": false, "False": false, "FALSE": false, "off": false, "Off": false, "OFF": false,
}

// yamlValue is the YAML document text as data, nil when it holds none, its
// plain values read as booleans where YAML 1.1 reads them so.
func yamlValue(text []byte) (any, error) {
	var node yaml.Node
	if err := yaml.Unmarshal(text, &node); err != nil {
		return nil, err
	}
	if node.Kind == 0 {
		return nil, nil
	}
	resolveBooleans(&node)
	var value any
	return value, node.Decode(&value)
}

// resolveBooleans retags the untagged, unquoted values under node that YAML
// 1.1 reads as booleans.
func resolveBooleans(node *yaml.Node) {
	switch node.Kind {
	case yaml.ScalarNode:
		written := yaml.TaggedStyle | yaml.SingleQuotedStyle | yaml.DoubleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle
		if value, ok := yaml11Booleans[node.Value]; ok && node.Style&written == 0 {
			node.Tag, node.Value = "!!bool", strconv.FormatBool(value)
		}
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			resolveBooleans(node.Content[i])
		}
	default:
		for _, child := range node.Content {
			resolveBooleans(child)
		}
	}
}

package setup

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// EffortField describes an editable provider option in the settings API.
type EffortField struct {
	Key     string   `json:"key"`
	Type    string   `json:"type"`
	Values  []string `json:"values"`
	Minimum *int64   `json:"minimum"`
	Maximum *int64   `json:"maximum"`
}

func effortOverlay(value any) (map[string]any, error) {
	result := map[string]any{}
	if value == nil || value == "" {
		return result, nil
	}
	rows, ok := value.(map[string]any)
	if !ok {
		return nil, invalidSetting("'effort' must be a mapping of level to settings.")
	}
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		level := strings.ToLower(strings.TrimSpace(key))
		if level == "default" {
			return nil, invalidSetting("'effort.default' can never be applied, because default means 'do not intervene'. Put settings that should always apply in 'parameters' instead.")
		}
		if level != "low" && level != "high" {
			return nil, invalidSetting(fmt.Sprintf("Unknown effort '%s'. Expected one of: low, default, high.", key))
		}
		if _, ok := rows[key].(map[string]any); !ok {
			return nil, invalidSetting(fmt.Sprintf("'effort.%s' must be a mapping of settings.", level))
		}
		result[level] = rows[key]
	}
	return result, nil
}

func effortFields(value any) ([]EffortField, error) {
	result := []EffortField{}
	if value == nil || value == "" {
		return result, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, invalidSetting("effort_fields must be a list of descriptors")
	}
	for _, item := range items {
		m := mappingValue(item)
		key, _ := m["key"].(string)
		kind, _ := m["type"].(string)
		field := EffortField{Key: strings.TrimSpace(key), Type: strings.TrimSpace(kind), Values: []string{}}
		if field.Key == "" || !slices.Contains([]string{"enum", "integer", "boolean", "string", "model_id"}, field.Type) {
			return nil, invalidSetting("invalid effort field descriptor")
		}
		if value := m["values"]; value != nil {
			values, ok := value.([]any)
			if !ok {
				return nil, invalidSetting("effort field values must be a list")
			}
			for _, v := range values {
				field.Values = append(field.Values, pythonText(v))
			}
		}
		if field.Type == "enum" && len(field.Values) == 0 {
			return nil, invalidSetting("enum effort field needs values")
		}
		for _, bound := range []struct {
			name string
			dest **int64
		}{{"minimum", &field.Minimum}, {"maximum", &field.Maximum}} {
			if value := m[bound.name]; value != nil && value != "" {
				n, err := strconv.ParseInt(pythonText(value), 10, 64)
				if err != nil {
					return nil, invalidSetting(fmt.Sprintf("'%s' is not a whole number.", pythonText(value)))
				}
				*bound.dest = &n
			}
		}
		result = append(result, field)
	}
	return result, nil
}

func integer(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case uint64:
		if v <= math.MaxInt64 {
			return int64(v), true
		}
	case float64:
		if v == math.Trunc(v) && v >= -1<<63 && v < 1<<63 {
			return int64(v), true
		}
	}
	return 0, false
}

func checkEffort(provider string, fields []EffortField, effort, parameters map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	catalog := make(map[string]EffortField, len(fields))
	for _, field := range fields {
		catalog[field.Key] = field
	}
	settings := maps.Clone(effort)
	settings["parameters"] = parameters
	var problems []string
	for _, section := range slices.Sorted(maps.Keys(settings)) {
		flatten(mappingValue(settings[section]), "", func(key string, value any) {
			field, ok := catalog[key]
			message := "not a setting this provider accepts (expected one of: " + strings.Join(slices.Sorted(maps.Keys(catalog)), ", ") + ")"
			if ok {
				message = field.problem(value)
			}
			if message != "" {
				problems = append(problems, section+"."+key+": "+message)
			}
		})
	}
	if len(problems) > 0 {
		return &InvalidIntelligence{"invalid_effort_settings", fmt.Sprintf("provider '%s': %s", provider, strings.Join(problems, "; "))}
	}
	return nil
}

func flatten(settings map[string]any, prefix string, visit func(string, any)) {
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		value := settings[key]
		if m, ok := value.(map[string]any); ok {
			flatten(m, prefix+key+".", visit)
		} else {
			visit(prefix+key, value)
		}
	}
}

func (f EffortField) problem(value any) string {
	switch f.Type {
	case "enum":
		if !slices.Contains(f.Values, pythonText(value)) {
			return "must be one of: " + strings.Join(f.Values, ", ")
		}
	case "integer":
		n, ok := integer(value)
		switch {
		case !ok:
			return "must be a whole number"
		case f.Minimum != nil && n < *f.Minimum:
			return fmt.Sprintf("must be at least %d", *f.Minimum)
		case f.Maximum != nil && n > *f.Maximum:
			return fmt.Sprintf("must be at most %d", *f.Maximum)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return "must be true or false"
		}
	default:
		if _, ok := value.(string); !ok {
			return "must be text"
		}
	}
	return ""
}

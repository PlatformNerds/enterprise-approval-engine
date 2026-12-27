package config

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type schemaNode struct {
	Ref                  string                `json:"$ref"`
	Type                 any                   `json:"type"`
	Pattern              string                `json:"pattern"`
	Properties           map[string]schemaNode `json:"properties"`
	Items                *schemaNode           `json:"items"`
	AdditionalProperties json.RawMessage       `json:"additionalProperties"`
}

// TestSchemaMatchesConfig keeps schema.json, which editors use, in step with
// the keys that are really accepted.
func TestSchemaMatchesConfig(t *testing.T) {
	data, err := os.ReadFile("../../schema.json")
	require.NoError(t, err)
	var schema struct {
		schemaNode
		Definitions map[string]schemaNode `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(data, &schema))

	resolve := func(n schemaNode) schemaNode {
		if name, ok := strings.CutPrefix(n.Ref, "#/definitions/"); ok {
			require.Contains(t, schema.Definitions, name)
			return schema.Definitions[name]
		}
		return n
	}
	var compare func(path string, typ reflect.Type, n schemaNode)
	compare = func(path string, typ reflect.Type, n schemaNode) {
		n = resolve(n)
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch {
		case typ == reflect.TypeFor[Duration]():
			assert.Equal(t, []any{"string", "integer"}, n.Type, path)
			for _, ok := range []string{"0", "72h", "1h30m", "0.5h"} {
				assert.Regexp(t, regexp.MustCompile(n.Pattern), ok, path)
			}
		case typ.Kind() == reflect.Map:
			var value schemaNode
			require.NoError(t, json.Unmarshal(n.AdditionalProperties, &value), path)
			compare(path+".*", typ.Elem(), value)
		case typ.Kind() == reflect.Slice:
			require.NotNil(t, n.Items, path)
			compare(path+"[]", typ.Elem(), *n.Items)
		case typ.Kind() == reflect.Struct:
			assert.Equal(t, "false", string(n.AdditionalProperties), "%s must reject unknown keys", path)
			keys := map[string]bool{}
			for i := range typ.NumField() {
				key, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ",")
				keys[key] = true
				if prop, ok := n.Properties[key]; assert.True(t, ok, "%s.%s is missing from schema.json", path, key) {
					compare(path+"."+key, typ.Field(i).Type, prop)
				}
			}
			for key := range n.Properties {
				assert.True(t, keys[key], "%s.%s is only in schema.json", path, key)
			}
		}
	}
	compare("config", reflect.TypeFor[Config](), schema.schemaNode)
}

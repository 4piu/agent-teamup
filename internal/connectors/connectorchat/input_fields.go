package connectorchat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// checkCanonicalFields makes struct decoding agree with the case-sensitive
// field names in the published schemas. encoding/json alone accepts aliases
// even with DisallowUnknownFields, which can bypass raw field checks.
func checkCanonicalFields(raw []byte, target any) error {
	return checkInputFields(raw, reflect.TypeOf(target))
}

func checkInputFields(raw []byte, typ reflect.Type) error {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	} // The decoder reports malformed values.
	switch typ.Kind() {
	case reflect.Struct:
		if raw[0] != '{' {
			return nil
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		allowed := inputStructFields(typ)
		for name, value := range fields {
			field, ok := allowed[name]
			if !ok {
				return fmt.Errorf("json: unknown field %q", name)
			}
			if err := checkInputFields(value, field); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		if raw[0] != '[' {
			return nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		for _, value := range items {
			if err := checkInputFields(value, typ.Elem()); err != nil {
				return err
			}
		}
	}
	// Map/interface contents (such as worker args) keep their own validators.
	return nil
}

func inputStructFields(typ reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type)
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" && field.Anonymous {
			embedded := field.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				for name, typ := range inputStructFields(embedded) {
					fields[name] = typ
				}
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		fields[name] = field.Type
	}
	return fields
}

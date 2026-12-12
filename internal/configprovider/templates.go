package configprovider

import "encoding/json"

// TemplateIDs returns the template IDs in their applied order.
func TemplateIDs(data []byte) []string {
	_, order, _ := objectFields(data)
	return order
}

// overlayTemplates receives two validated objects. A replacement keeps the
// default's position and its value comes entirely from the folder.
func overlayTemplates(defaults, folder []byte) []byte {
	if defaults == nil {
		return folder
	}
	fields, order, _ := objectFields(defaults)
	overrides, folderOrder, _ := objectFields(folder)
	for _, id := range folderOrder {
		if _, exists := fields[id]; !exists {
			order = append(order, id)
		}
		fields[id] = overrides[id]
	}
	data := []byte{'{'}
	for i, id := range order {
		if i > 0 {
			data = append(data, ',')
		}
		key, _ := json.Marshal(id)
		data = append(data, key...)
		data = append(data, ':')
		data = append(data, fields[id]...)
	}
	return append(data, '}')
}

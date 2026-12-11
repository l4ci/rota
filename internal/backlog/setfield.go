package backlog

import (
	"slices"
	"strings"

	ms "github.com/l4ci/rota/internal/milestone"
)

// normalizeSetField applies the common input rules before either backend reads
// storage: an invalid field or milestone ID wins over an unknown or closed item.
// Detail pointers remain file-only; existence checks belong to that backend.
func normalizeSetField(field, value string, allowDetail bool) (string, string, error) {
	field = strings.ToLower(field)
	allowed := SettableFields
	if !allowDetail {
		allowed = slices.DeleteFunc(slices.Clone(allowed), func(s string) bool { return s == "detail" })
	}
	if !slices.Contains(allowed, field) {
		return "", "", errf(ErrInvalid, "%s is not a settable field; pick one of %s", field, strings.Join(allowed, "/"))
	}
	value = oneLine(value)
	if field == "milestone" && value != "" && ms.LeadingID(value) != value {
		return "", "", errf(ErrInvalid, "expected one milestone ID like M07, got '%s'", value)
	}
	return field, value, nil
}

package backlog

import (
	"slices"
	"strings"

	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/strutil"
)

// normalizeSetField applies the common input rules before either backend reads
// storage: an invalid field or milestone ID wins over an unknown or closed item.
// Detail pointers and milestone lists remain file-only; existence checks belong
// to each backend.
func normalizeSetField(field, value string, fileMode bool) (string, string, error) {
	field = strings.ToLower(field)
	allowed := SettableFields
	if !fileMode {
		allowed = slices.DeleteFunc(slices.Clone(allowed), func(s string) bool { return s == "detail" })
	}
	if !slices.Contains(allowed, field) {
		return "", "", errf(ErrInvalid, "%s is not a settable field; pick one of %s", field, strings.Join(allowed, "/"))
	}
	// Fold whitespace first so control whitespace still separates words.
	value = oneLine(strutil.Sanitize(oneLine(value), false))
	if field == "milestone" && value != "" {
		ids := strings.Split(value, ",")
		if !fileMode && len(ids) != 1 {
			return "", "", errf(ErrInvalid, "expected one milestone ID like M07, got '%s'", value)
		}
		for i, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" || ms.LeadingID(id) != id {
				return "", "", errf(ErrInvalid, "expected one milestone ID like M07, got '%s'", id)
			}
			ids[i] = id
		}
		value = strings.Join(ids, ", ")
	}
	return field, value, nil
}

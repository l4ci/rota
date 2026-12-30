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
	value, err := normalizeFieldValue(field, value, fileMode)
	if err != nil {
		return "", "", err
	}
	return field, value, nil
}

// normalizeFieldValue is the one value rule Create and set-field share: fold
// whitespace, strip control and format runes, fold again, then hold a milestone
// to the ID grammar (one ID in issue mode, a comma list joined ", " in file mode).
// File mode stores Related IDs bracketed; issue mode adds the brackets on read.
func normalizeFieldValue(field, value string, fileMode bool) (string, error) {
	value = cleanFieldValue(value)
	if strings.ToLower(field) == "milestone" && value != "" {
		ids := strings.Split(value, ",")
		if !fileMode && len(ids) != 1 {
			return "", errf(ErrInvalid, "expected one milestone ID like M07, got '%s'", value)
		}
		for i, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" || ms.LeadingID(id) != id {
				return "", errf(ErrInvalid, "expected one milestone ID like M07, got '%s'", id)
			}
			ids[i] = id
		}
		value = strings.Join(ids, ", ")
	}
	if fileMode && strings.ToLower(field) == "related" {
		value = bracketIDs(value)
	}
	return value, nil
}

// cleanFieldValue folds whitespace first so control whitespace still separates
// words, strips control and format runes, then folds again.
func cleanFieldValue(value string) string {
	return oneLine(strutil.Sanitize(oneLine(value), false))
}

package textutil

import (
	"regexp"
	"strings"
)

// The platform owns calendar validation and scheduling. Check only the wire
// shape here, so reminder text can't slip into an incomplete expression.
var cronField = regexp.MustCompile(`^[0-9a-zA-Z*/,-]+$`)

func IsCronExpression(expr string) bool {
	fields := strings.Fields(expr)
	if len(expr) > 256 || len(fields) != 5 || strings.Join(fields, " ") != expr {
		return false
	}
	for _, field := range fields {
		if !cronField.MatchString(field) {
			return false
		}
	}
	return true
}

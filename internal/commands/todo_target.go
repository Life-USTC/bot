package commands

import (
	"errors"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/textutil"
)

var errCapabilityQuotedTaskTarget = errors.New("quoted task card does not contain the target number")

// IsTaskDetail identifies the single-target reads that must bind a quoted row.
func (inv Invocation) IsTaskDetail() bool {
	return (inv.ID() == CapabilityTodo || inv.ID() == CapabilityHomework) && len(inv.Args) == 2 && firstArgIs(inv.Args, "get")
}

// BindQuotedTaskNumber replaces one displayed position with the original ID.
// The host calls this only for a quoted command after splitting its batch.
func BindQuotedTaskNumber(invocation Invocation, ids map[int]string) (Invocation, error) {
	if !invocation.IsTaskDetail() && !personalMutationNeedsTarget(invocation) {
		return invocation, nil
	}
	target := invocation.Args[1]
	if !firstArgIs(invocation.Args, "update") {
		target = joinedArgs(invocation.Args[1:])
	}
	number := textutil.PlainDigits(strings.TrimSpace(target))
	if !targetNumberPattern.MatchString(number) {
		return invocation, nil
	}
	index, err := strconv.Atoi(number)
	id := ids[index]
	if err != nil || index < 1 || id == "" {
		return invocation, errCapabilityQuotedTaskTarget
	}
	invocation.Args = append([]string(nil), invocation.Args...)
	invocation.Args[1] = "id:" + id
	return invocation, nil
}

// todoTargetID returns the ID from an explicit id:<id> target. The second
// result stays true for an empty ID so callers can reject malformed explicit
// targets without falling back to a list lookup.
func todoTargetID(target string) (string, bool) {
	id, explicit := strings.CutPrefix(strings.TrimSpace(target), "id:")
	if !explicit {
		return "", false
	}
	return strings.TrimSpace(id), true
}

func todoTargetItem(target string) (map[string]any, bool) {
	id, explicit := todoTargetID(target)
	if !explicit || id == "" {
		return nil, false
	}
	return map[string]any{"id": id}, true
}

func allTodoTargetsExplicitIDs(targets []string) bool {
	if len(targets) == 0 {
		return false
	}
	for _, target := range targets {
		if _, explicit := todoTargetID(target); !explicit {
			return false
		}
	}
	return true
}

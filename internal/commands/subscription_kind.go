package commands

import "github.com/Life-USTC/Bot/internal/lifedata"

// The private list groups by semester and doubles as the role readback.
// A missing role must stay distinct from a confirmed regular membership.
func formatSubscribedSection(section map[string]any) string {
	course := lifedata.CourseLabel(lifedata.NestedString(section, "course", "namePrimary", "nameCn", "name"), section)
	if kind := lifedata.MembershipKind(section); kind != lifedata.SubscriptionKindRegular && lifedata.SubscriptionKindLabel(kind) == "" {
		course += "（身份未确认）"
	}
	return formatCodeLabelLine(listCell(lifedata.FirstString(section, "code")), listCell(course))
}

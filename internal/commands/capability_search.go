package commands

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/Life-USTC/Bot/internal/textutil"
)

// CapabilitySearchOptions controls the registry-backed documentation search.
// SharedConversation removes private capabilities and private examples from
// the result before ranking, so a caller cannot accidentally advertise a
// personal-data command in a shared chat.
type CapabilitySearchOptions struct {
	SharedConversation bool
	Limit              int
}

// CapabilityDocumentation is the complete structured documentation for one
// registered capability. Metadata is derived from the same invocation policy
// used by execution; Examples retain exact normalized arguments.
type CapabilityDocumentation struct {
	ID        CapabilityID             `json:"id"`
	Forms     []string                 `json:"forms"`
	Group     string                   `json:"group"`
	Topic     string                   `json:"topic"`
	Title     string                   `json:"title"`
	Summary   string                   `json:"summary"`
	Effect    CapabilityEffect         `json:"effect"`
	DataScope DataScope                `json:"dataScope"`
	Exposure  ResultExposure           `json:"exposure"`
	Examples  []CapabilityUsageExample `json:"examples"`
	Shortcuts []CapabilityUsageExample `json:"shortcuts"`
}

// Build each audience’s index on first use. The registry is immutable after
// startup. Only copies of matching entries leave this package.
type capabilitySearchEntry struct {
	CapabilityDocumentation
	forms           []string
	fields, markers string
}

var (
	publicDocumentation  = sync.OnceValue(func() []capabilitySearchEntry { return buildDocumentationIndex(true) })
	privateDocumentation = sync.OnceValue(func() []capabilitySearchEntry { return buildDocumentationIndex(false) })
)

func documentationIndex(shared bool) []capabilitySearchEntry {
	if shared {
		return publicDocumentation()
	}
	return privateDocumentation()
}

func buildDocumentationIndex(shared bool) []capabilitySearchEntry {
	var index []capabilitySearchEntry
	for _, descriptor := range capabilityDescriptors {
		doc := capabilityDocumentationFor(descriptor, shared)
		if doc == nil {
			continue
		}
		forms := make([]string, len(doc.Forms))
		for i, form := range doc.Forms {
			forms[i] = normalizeCapabilitySearchText(form)
		}
		markers := append([]string{string(doc.ID), doc.Title}, doc.Forms...)
		index = append(index, capabilitySearchEntry{
			CapabilityDocumentation: *doc,
			forms:                   forms,
			fields:                  strings.Join(capabilityDocumentationSearchFields(*doc), "\x00"),
			markers:                 strings.ToLower(strings.Join(markers, "\x00")),
		})
	}
	sort.Slice(index, func(i, j int) bool { return index[i].ID < index[j].ID })
	return index
}

func documentationForTopic(shared bool, topic string, limit int) []CapabilityDocumentation {
	docs := []CapabilityDocumentation{}
	for _, entry := range documentationIndex(shared) {
		doc := entry.CapabilityDocumentation
		if topic == "shortcuts" {
			if len(doc.Shortcuts) == 0 {
				continue
			}
			doc.Examples = nil
		} else if topic != "" && doc.Topic != topic {
			continue
		}
		docs = append(docs, copyCapabilityDocumentation(doc))
		if limit > 0 && len(docs) == limit {
			break
		}
	}
	return docs
}

// SearchCapabilityDocumentation searches the registry using IDs, forms,
// titles, summaries, and executable examples. Equal scores use stable ID
// order. Shared conversations are filtered before ranking.
func SearchCapabilityDocumentation(query string, options CapabilitySearchOptions) []CapabilityDocumentation {
	query = normalizeCapabilitySearchText(query)
	if query == "" {
		return documentationForTopic(options.SharedConversation, "", options.Limit)
	}
	queryTokens := strings.Fields(query)
	index := documentationIndex(options.SharedConversation)
	type match struct{ index, score int }
	results := make([]match, 0, len(index))
	for i := range index {
		if score, ok := capabilityDocumentationScore(query, queryTokens, index[i]); ok {
			results = append(results, match{i, score})
		}
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].score > results[j].score })
	if options.Limit > 0 && len(results) > options.Limit {
		results = results[:options.Limit]
	}
	docs := make([]CapabilityDocumentation, 0, len(results))
	for _, result := range results {
		docs = append(docs, copyCapabilityDocumentation(index[result.index].CapabilityDocumentation))
	}
	return docs
}

func capabilityDocumentationFor(descriptor CapabilityDescriptor, shared bool) *CapabilityDocumentation {
	usage := descriptor.Usage()
	documentation := &CapabilityDocumentation{
		ID:        usage.ID,
		Forms:     usage.Forms,
		Group:     usage.Group,
		Topic:     usage.Group,
		Title:     descriptor.Help.Title,
		Summary:   helpSummary(descriptor, shared),
		Effect:    usage.Effect,
		DataScope: usage.DataScope,
		Exposure:  usage.Exposure,
		Examples:  usage.Examples,
		Shortcuts: copyUsageExamples(descriptor.Help.Shortcuts),
	}
	if shared {
		private := func(example CapabilityUsageExample) bool { return example.DataScope != DataScopePublic }
		documentation.Examples = slices.DeleteFunc(documentation.Examples, private)
		documentation.Shortcuts = slices.DeleteFunc(documentation.Shortcuts, private)
		if documentation.DataScope != DataScopePublic && len(documentation.Examples) == 0 && len(documentation.Shortcuts) == 0 {
			return nil
		}
	}
	return documentation
}

func capabilityDocumentationScore(query string, queryTokens []string, documentation capabilitySearchEntry) (int, bool) {
	joined, markers := documentation.fields, documentation.markers
	score := 0
	strongMatch := false
	if query == strings.ToLower(string(documentation.ID)) {
		score += 10000
		strongMatch = true
	}
	for _, form := range documentation.forms {
		switch {
		case query == form:
			score += 9000
			strongMatch = true
		case strings.HasPrefix(form, query):
			score += 5000
			strongMatch = true
		case strings.Contains(form, query):
			score += 3000
			strongMatch = true
		case containsHan(form) && strings.Contains(query, form):
			score += 2500
			strongMatch = true
		}
	}
	matchedToken := strongMatch
	hanMatches := 0
	markerHanMatches := 0
	for _, token := range queryTokens {
		if token == "" {
			continue
		}
		if containsHan(token) {
			hanMatches += textutil.MeaningfulSearchTokenMatches(token, joined)
			markerHanMatches += textutil.MeaningfulSearchTokenMatches(token, markers)
			// Natural Chinese searches often have no word boundaries and include
			// polite or action words. Rank on meaningful overlapping terms.
			continue
		}
		if textutil.MeaningfulSearchTokenMatches(token, joined) > 0 {
			score += 1000
			matchedToken = true
			if strings.Contains(strings.ToLower(string(documentation.ID)), token) {
				score += 300
			}
			continue
		}
		// Search queries commonly contain several synonyms in both languages.
		// Treat them as ranking hints; requiring every hint would discard the
		// correct command whenever one synonym is absent from its documentation.
		continue
	}
	// One generic grammatical overlap is too weak to select a capability.
	// Exact IDs/forms remain sufficient; fuzzy Han matching needs two pieces
	// of domain evidence across the complete query.
	if hanMatches >= 2 || markerHanMatches > 0 {
		score += hanMatches * 500
		matchedToken = true
	}
	if score == 0 || (!matchedToken && query != strings.ToLower(string(documentation.ID))) {
		return 0, false
	}
	return score, true
}

func containsHan(value string) bool {
	for _, r := range value {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func capabilityDocumentationSearchFields(documentation CapabilityDocumentation) []string {
	fields := []string{
		strings.ToLower(string(documentation.ID)),
		strings.ToLower(documentation.Title),
	}
	fields = append(fields, strings.ToLower(documentation.Summary))
	for _, form := range documentation.Forms {
		fields = append(fields, strings.ToLower(form))
	}
	for _, example := range documentation.Examples {
		fields = append(fields, strings.ToLower(example.Command), strings.ToLower(example.Description), strings.ToLower(string(example.Capability)))
		fields = append(fields, strings.ToLower(strings.Join(example.Arguments, " ")))
	}
	for _, shortcut := range documentation.Shortcuts {
		fields = append(fields, strings.ToLower(shortcut.Command), strings.ToLower(shortcut.Description))
	}
	return fields
}

var capabilitySearchSeparators = strings.NewReplacer(
	"/", " ",
	"-", " ",
	"_", " ",
	"（", " ",
	"）", " ",
	"(", " ",
	")", " ",
	"：", " ",
	":", " ",
	"，", " ",
	",", " ",
)

func normalizeCapabilitySearchText(value string) string {
	value = capabilitySearchSeparators.Replace(strings.ToLower(value))
	return strings.Join(strings.Fields(value), " ")
}

func copyCapabilityDocumentation(documentation CapabilityDocumentation) CapabilityDocumentation {
	documentation.Forms = append([]string(nil), documentation.Forms...)
	documentation.Examples = copyUsageExamples(documentation.Examples)
	documentation.Shortcuts = copyUsageExamples(documentation.Shortcuts)
	return documentation
}

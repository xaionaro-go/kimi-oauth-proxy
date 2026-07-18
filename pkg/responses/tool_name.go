package responses

import (
	"fmt"
	"strings"
)

// maxToolNameLength is the upstream function-name length limit.
const maxToolNameLength = 64

// flattenToolName maps a Responses namespace+name pair to the upstream
// chat function name "<namespace>-<name>". The separator is a dash
// because the upstream rejects dots in tool names (probe-proven). A
// dash inside the namespace itself is harmless: every declared name
// resolves exactly through ToolNameUnflattener's map, and the
// first-dash split applies only to undeclared (hallucinated) names. A
// flattened name beyond the upstream limit is reported as a warning.
func flattenToolName(
	namespace string,
	name string,
) (string, []string) {
	flattened := name
	if namespace != "" {
		flattened = namespace + "-" + name
	}
	var warnings []string
	if len(flattened) > maxToolNameLength {
		warnings = append(warnings, fmt.Sprintf(
			"flattened tool name %q is %d chars, over the %d char upstream limit",
			flattened, len(flattened), maxToolNameLength))
	}
	return flattened, warnings
}

// unflattenToolName maps an upstream chat function name back to its
// Responses namespace+name pair by splitting at the FIRST dash; a name
// without a dash has no namespace.
func unflattenToolName(flattened string) (string, string) {
	namespace, name, found := strings.Cut(flattened, "-")
	if !found {
		return "", flattened
	}
	return namespace, name
}

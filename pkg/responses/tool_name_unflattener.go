package responses

import "fmt"

// NamespacedName is a tool's declared identity: its namespace ("" for
// top-level functions) and its name within it.
type NamespacedName struct {
	Namespace string
	Name      string
}

// ToolNameUnflattener maps flattened upstream tool names back to their
// declared namespace+name pair. It OWNS flattening (both call sites go
// through Add), so the wire name and the map entry cannot drift. One
// instance serves one request (the collision-dedup state is
// request-scoped).
type ToolNameUnflattener struct {
	byFlattened     map[string]NamespacedName
	collisionWarned map[string]bool
}

func NewToolNameUnflattener() *ToolNameUnflattener {
	return &ToolNameUnflattener{
		byFlattened:     map[string]NamespacedName{},
		collisionWarned: map[string]bool{},
	}
}

// Add flattens namespace+name for the wire and registers the pair for
// exact resolution, returning the flattened name and any warnings. A
// collision (the same flattened name claimed by a DIFFERENT pair) warns
// once per flattened name and then last-wins: declarations register
// after history, so the declared pair resolves. Identical re-Adds never
// warn.
func (u *ToolNameUnflattener) Add(
	namespace string,
	name string,
) (string, []string) {
	flattened, warnings := flattenToolName(namespace, name)
	pair := NamespacedName{Namespace: namespace, Name: name}
	if existing, ok := u.byFlattened[flattened]; ok && existing != pair && !u.collisionWarned[flattened] {
		u.collisionWarned[flattened] = true
		warnings = append(warnings, fmt.Sprintf(
			"flattened tool name %q is claimed by both %v and %v; the last registration wins",
			flattened, existing, pair))
	}
	u.byFlattened[flattened] = pair
	return flattened, warnings
}

// Resolve maps a flattened wire name back to its pair: every declared
// pair resolves exactly (on a warn-logged flattening collision the
// last-registered, declared pair wins); an undeclared (e.g.
// hallucinated) name falls back to the first-dash split, and codex may
// then report an unknown tool (the exact dispatch branch for that is
// not source-verified).
func (u *ToolNameUnflattener) Resolve(flattened string) NamespacedName {
	if pair, ok := u.byFlattened[flattened]; ok {
		return pair
	}
	namespace, name := unflattenToolName(flattened)
	return NamespacedName{Namespace: namespace, Name: name}
}

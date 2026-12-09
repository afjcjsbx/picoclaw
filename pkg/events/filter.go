package events

// Filter decides whether an event should pass through an EventChannel.
type Filter func(Event) bool

// MatchKind matches events whose kind is in kinds. Empty kinds match all events.
func MatchKind(kinds ...Kind) Filter {
	if len(kinds) == 0 {
		return matchAll
	}

	allowed := make(map[Kind]struct{}, len(kinds))
	for _, kind := range kinds {
		allowed[kind] = struct{}{}
	}

	return func(evt Event) bool {
		_, ok := allowed[evt.Kind]
		return ok
	}
}

// MatchSource matches events emitted by component and, optionally, one of names.
func MatchSource(component string, names ...string) Filter {
	if component == "" && len(names) == 0 {
		return matchAll
	}

	allowedNames := make(map[string]struct{}, len(names))
	for _, name := range names {
		allowedNames[name] = struct{}{}
	}

	return func(evt Event) bool {
		if component != "" && evt.Source.Component != component {
			return false
		}
		if len(allowedNames) == 0 {
			return true
		}
		_, ok := allowedNames[evt.Source.Name]
		return ok
	}
}

func matchAll(Event) bool {
	return true
}

func matchesFilters(filters []Filter, evt Event) bool {
	for _, filter := range filters {
		if filter != nil && !filter(evt) {
			return false
		}
	}
	return true
}

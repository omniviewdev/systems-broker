package sshconfig

import "strings"

type matchCriterion struct {
	key      string
	argument string
	next     int
	negative bool
}

type criterionSubject struct {
	value string
	known bool
}

// matchConditions proves static criteria or rejects potentially matching unevaluated criteria.
// A proved false criterion excludes the whole block without evaluating any command.
func (s *resolution) matchConditions(node *directive) (bool, error) {
	matches := true
	unsupported := ""
	for index := 0; index < len(node.args); {
		criterion, err := parseMatchCriterion(node, index)
		if err != nil {
			return false, err
		}
		index = criterion.next
		if criterion.key == "all" {
			continue
		}
		if final, isPass := s.passCriterion(&criterion); isPass {
			matches = matches && final
			continue
		}
		subject, err := s.criterionValue(criterion.key)
		if err != nil {
			return false, err
		}
		if !subject.known {
			unsupported = criterion.key
			continue
		}
		matched, err := criterion.matches(node, subject.value)
		if err != nil {
			return false, err
		}
		matches = matches && matched
	}
	if !matches {
		return false, nil
	}
	if unsupported != "" {
		return false, incompatible(
			node,
			"Match "+unsupported+" cannot be fully evaluated statically; no command is run",
		)
	}
	return true, nil
}

func parseMatchCriterion(node *directive, index int) (matchCriterion, error) {
	raw := strings.ToLower(node.args[index])
	criterion := matchCriterion{
		key:      strings.TrimPrefix(raw, "!"),
		next:     index + 1,
		negative: strings.HasPrefix(raw, "!"),
	}
	switch criterion.key {
	case "all":
		if criterion.negative || !validMatchAll(node.args, index) {
			return matchCriterion{}, incompatible(node, "invalid Match all criteria")
		}
	case canonicalCriterion, finalCriterion:
	default:
		if criterion.next == len(node.args) {
			return matchCriterion{}, incompatible(node, "Match criterion is missing its argument")
		}
		criterion.argument = node.args[criterion.next]
		criterion.next++
	}
	return criterion, nil
}

func (c *matchCriterion) matches(node *directive, value string) (bool, error) {
	patterns := strings.Split(c.argument, ",")
	for _, pattern := range patterns {
		if pattern == "" || pattern == "!" {
			return false, incompatible(node, "empty Match pattern")
		}
	}
	matched := matchesPatterns(patterns, value, c.key == hostKeyword || c.key == "originalhost")
	if c.negative {
		matched = !matched
	}
	return matched, nil
}

func validMatchAll(args []string, index int) bool {
	if len(args) == 1 {
		return true
	}
	if len(args) != 2 || index != 1 {
		return false
	}
	first := strings.TrimPrefix(strings.ToLower(args[0]), "!")
	return first == canonicalCriterion || first == finalCriterion
}

func (s *resolution) criterionValue(key string) (criterionSubject, error) {
	switch key {
	case "originalhost":
		return criterionSubject{value: s.alias, known: true}, nil
	case "localuser":
		return criterionSubject{value: s.local.username, known: true}, nil
	case hostKeyword, userKeyword:
		server, err := s.connection()
		if err != nil {
			return criterionSubject{}, err
		}
		if key == hostKeyword {
			return criterionSubject{value: server.Host, known: true}, nil
		}
		return criterionSubject{value: server.User, known: true}, nil
	default:
		return criterionSubject{}, nil
	}
}

const (
	canonicalCriterion = "canonical"
	finalCriterion     = "final"
)

// passCriterion evaluates canonical and final as OpenSSH's match_cfg_line
// does: both hold only in the final pass, and final requests that pass.
// Hostname canonicalization is refused, so the final pass resolves HostName
// as the first pass did.
func (s *resolution) passCriterion(criterion *matchCriterion) (bool, bool) {
	if criterion.key != canonicalCriterion && criterion.key != finalCriterion {
		return false, false
	}
	if criterion.key == finalCriterion {
		s.wantFinal = true
	}
	return s.final != criterion.negative, true
}

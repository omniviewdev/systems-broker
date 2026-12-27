package policy

import (
	"fmt"
	"strings"
	"time"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// MaxSocketCommandsPerMinute is the command budget of one socket. It is
// shared by every policy of a broker session, whatever the arguments.
const MaxSocketCommandsPerMinute = 30

// Warnings reports problems that do not stop a policy from loading. A
// socket source whose requests alone need more than half of the socket's
// command budget gets a warning with the calculation: a second policy asking
// the same socket would then be refused part of its requests.
//
// A request runs at most once per effective interval: the largest of the
// policy's minimum interval, the source floor and the request's refresh
// period. A request that refreshes once per instance lifetime counts as
// zero. Requests with the same command and arguments are sent once.
func (p *Policy) Warnings() Diagnostics {
	var diagnostics Diagnostics
	for _, source := range p.sources {
		rules, _ := rulesFor(source.kind)
		if !rules.socket {
			continue
		}
		perMinute, terms := p.socketRate(source)
		if perMinute*2 <= MaxSocketCommandsPerMinute {
			continue
		}
		diagnostics = append(diagnostics, Diagnostic{
			Pointer: string(source.pointer), Code: pb.DiagnosticCode_DIAGNOSTIC_CODE_COMMAND_BUDGET,
			Message: fmt.Sprintf("source %s needs about %.1f commands per minute per socket (%s); the budget of a "+
				"socket is %d per minute for all policies of a session, and this is more than half of it. Raise "+
				"interval.min or give the dearer requests a longer refresh.every",
				source.name, perMinute, strings.Join(terms, " + "), MaxSocketCommandsPerMinute),
		})
	}
	return diagnostics
}

// socketRate adds up the commands per minute that the requests of one source
// send to each of its sockets, with one term per distinct command.
func (p *Policy) socketRate(source *Source) (float64, []string) {
	floor := max(p.minimum, source.floor())
	intervals := map[string]time.Duration{}
	var order []*Request
	for _, request := range p.requests {
		if request.source != source {
			continue
		}
		every, lifetime := request.Refresh()
		if lifetime {
			continue
		}
		interval := max(floor, every)
		key := string(request.bytes)
		known, seen := intervals[key]
		if !seen {
			order = append(order, request)
		}
		if !seen || interval < known {
			intervals[key] = interval
		}
	}
	var total float64
	terms := make([]string, 0, len(order))
	for _, request := range order {
		interval := intervals[string(request.bytes)]
		perMinute := float64(time.Minute) / float64(interval)
		total += perMinute
		terms = append(terms, fmt.Sprintf("%s %.1f every %s", request.Command(), perMinute, interval))
	}
	return total, terms
}

// SocketCommandsPerMinute returns the commands per minute the policy sends to
// one socket of its busiest socket source, or 0 when it reads no socket.
func (p *Policy) SocketCommandsPerMinute() float64 {
	var most float64
	for _, source := range p.sources {
		if rules, _ := rulesFor(source.kind); rules.socket {
			perMinute, _ := p.socketRate(source)
			most = max(most, perMinute)
		}
	}
	return most
}

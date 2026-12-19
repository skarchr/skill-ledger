package domain

type State string

const (
	StateConflicted  State = "conflicted"
	StateDiverged    State = "diverged"
	StateNative      State = "native"
	StateUnbound     State = "unbound"
	StateUnavailable State = "unavailable"
	StateOutdated    State = "outdated"
	StateCurrent     State = "current"
	StateUnchecked   State = "unchecked"
	StateRefreshing  State = "refreshing"
)

type Facts struct {
	Ownership            Ownership    `json:"ownership"`
	Conflict             bool         `json:"conflict"`
	LocalHash            string       `json:"local_hash,omitempty"`
	BaselineHash         string       `json:"baseline_hash,omitempty"`
	UpstreamChecked      bool         `json:"upstream_checked"`
	UpstreamUnconfigured bool         `json:"upstream_unconfigured"`
	UpstreamAvailable    bool         `json:"upstream_available"`
	UpstreamHash         string       `json:"upstream_hash,omitempty"`
	SecondaryDiagnostics []Diagnostic `json:"secondary_diagnostics,omitempty"`
}

func (f Facts) State() State {
	if f.Conflict {
		return StateConflicted
	}
	if f.Ownership == OwnershipImported && f.LocalHash != f.BaselineHash {
		return StateDiverged
	}
	if f.Ownership == OwnershipNative {
		return StateNative
	}
	if !f.UpstreamChecked {
		return StateUnchecked
	}
	if f.UpstreamUnconfigured {
		return StateUnbound
	}
	if !f.UpstreamAvailable {
		return StateUnavailable
	}
	if f.UpstreamHash != f.BaselineHash {
		return StateOutdated
	}
	return StateCurrent
}

type Severity string

const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

type Diagnostic struct {
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	Skill    string   `json:"skill,omitempty"`
}

type ActionKind string

const (
	ActionCreate ActionKind = "create"
	ActionUpdate ActionKind = "update"
	ActionRemove ActionKind = "remove"
	ActionNoop   ActionKind = "noop"
)

type Action struct {
	Kind   ActionKind `json:"kind"`
	Skill  string     `json:"skill"`
	Target string     `json:"target,omitempty"`
	Detail string     `json:"detail,omitempty"`
}

type Plan struct {
	Actions     []Action     `json:"actions"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

func (p Plan) HasChanges() bool {
	for _, action := range p.Actions {
		if action.Kind != ActionNoop {
			return true
		}
	}
	return false
}

func (p Plan) HasErrors() bool {
	for _, diagnostic := range p.Diagnostics {
		if diagnostic.Severity == SeverityError {
			return true
		}
	}
	return false
}

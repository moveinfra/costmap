package awssetup

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Stack is what cloudformation:DescribeStacks says about one stack.
type Stack struct {
	Status       string
	StatusReason string
	Parameters   map[string]string
	Outputs      map[string]string
}

// StackEvent is one entry of cloudformation:DescribeStackEvents.
type StackEvent struct {
	Time         time.Time
	LogicalID    string
	ResourceType string
	Status       string
	Reason       string
}

// ErrStackNotFound is what a StackAPI returns for a stack that does not exist (yet).
var ErrStackNotFound = errors.New("stack not found")

// StackAPI is the part of CloudFormation the setup reads, with the base profile in the region of the stack.
type StackAPI interface {
	DescribeStack(ctx context.Context, name string) (Stack, error)
	// StackEvents returns the newest events first, as CloudFormation does.
	StackEvents(ctx context.Context, name string) ([]StackEvent, error)
}

// States of the stack as the page shows them.
const (
	StateWaiting  = "waiting"  // no stack of that name yet: the user has not clicked "Create stack"
	StateCreating = "creating" // being created (or updated)
	StateComplete = "complete" // created; RoleARN is set
	StateFailed   = "failed"   // failed, rolled back, being deleted, or not usable; Message says why
)

// Status is one look at the stack.
type Status struct {
	State   string `json:"state"`
	Stack   string `json:"stack_status,omitempty"` // CloudFormation's status, e.g. CREATE_IN_PROGRESS
	Message string `json:"message"`
	// Events are the newest events of the stack, at most eight, for the progress and for a failure.
	Events  []EventView `json:"events,omitempty"`
	RoleARN string      `json:"role_arn,omitempty"`
}

// EventView is one stack event as the page shows it.
type EventView struct {
	Time     time.Time `json:"time"`
	Resource string    `json:"resource"`
	Status   string    `json:"status"`
	Reason   string    `json:"reason,omitempty"`
}

const maxEvents = 8

// CheckStack looks at the stack once and says where it is. principal is the principal the stack must trust: a stack
// of that name that trusts someone else cannot be used by the profile CostMap would write, and is reported as
// failed. The page calls this every few seconds until the state is complete or failed.
func CheckStack(ctx context.Context, api StackAPI, principal string) (Status, error) {
	st, err := api.DescribeStack(ctx, StackName)
	if errors.Is(err, ErrStackNotFound) {
		return Status{State: StateWaiting, Message: "No stack yet. In AWS, tick the acknowledgement and click Create stack."}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("cloudformation:DescribeStacks: %w", err)
	}
	out := Status{Stack: st.Status}
	events := func() {
		evs, err := api.StackEvents(ctx, StackName)
		if err != nil {
			return // the events only add detail; the status stands without them
		}
		out.Events = eventViews(evs)
	}
	switch {
	case st.Status == "CREATE_COMPLETE" || st.Status == "UPDATE_COMPLETE" || st.Status == "UPDATE_ROLLBACK_COMPLETE":
		if got := st.Parameters[ParamPrincipal]; got != "" && got != principal {
			out.State = StateFailed
			out.Message = "A stack named " + StackName + " already exists in this region and trusts " + got +
				", not " + principal + ". Use the base profile of that principal, or delete the stack in AWS and start again."
			return out, nil
		}
		arn := st.Outputs[OutputRoleArn]
		if !roleARNRE.MatchString(arn) {
			out.State = StateFailed
			out.Message = "The stack " + StackName + " has no RoleArn output. It was not made from the CostMap template; delete it in AWS and start again."
			return out, nil
		}
		out.State, out.RoleARN = StateComplete, arn
		out.Message = "The stack is complete. The role is " + arn + "."
		return out, nil
	case strings.HasSuffix(st.Status, "_IN_PROGRESS") && !strings.Contains(st.Status, "ROLLBACK") && !strings.HasPrefix(st.Status, "DELETE"):
		events()
		out.State = StateCreating
		out.Message = "Creating the stack… (" + st.Status + ")"
		return out, nil
	default:
		// ROLLBACK_*, *_FAILED, DELETE_*, UPDATE_ROLLBACK_IN_PROGRESS, IMPORT_ROLLBACK_* and anything new.
		events()
		out.State = StateFailed
		reason := failureReason(out.Events, st.StatusReason)
		out.Message = "The stack did not complete (" + st.Status + ")."
		if reason != "" {
			out.Message += " " + reason
		}
		if !strings.HasPrefix(st.Status, "DELETE_IN") {
			out.Message += " Delete the stack " + StackName + " in AWS, then start again."
		}
		return out, nil
	}
}

func eventViews(evs []StackEvent) []EventView {
	evs = append([]StackEvent(nil), evs...)
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Time.After(evs[j].Time) })
	if len(evs) > maxEvents {
		evs = evs[:maxEvents]
	}
	out := make([]EventView, 0, len(evs))
	for _, e := range evs {
		name := e.LogicalID
		if e.ResourceType != "" {
			name += " (" + e.ResourceType + ")"
		}
		out = append(out, EventView{Time: e.Time, Resource: name, Status: e.Status, Reason: clip(e.Reason, 400)})
	}
	return out
}

// failureReason is the first reason of a failed resource, oldest first (the cause; later ones are its
// consequences), else the stack's own reason.
func failureReason(evs []EventView, stackReason string) string {
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		if strings.HasSuffix(e.Status, "_FAILED") && e.Reason != "" && !strings.Contains(e.Reason, "Resource creation cancelled") {
			return "Cause: " + e.Resource + ": " + e.Reason
		}
	}
	if stackReason != "" {
		return "Reason: " + clip(stackReason, 400)
	}
	return ""
}

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

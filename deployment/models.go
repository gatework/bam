package deployment

import (
	"encoding/json"
	"errors"
)

// Kind identifies a concrete RESTful v2 deployment resource.
type Kind string

// Supported deployment kinds.
const (
	KindFull         Kind = "FullDeployment"
	KindDifferential Kind = "DifferentialDeployment"
	KindQuick        Kind = "QuickDeployment"
	KindValidation   Kind = "ValidationDeployment"
	KindSelective    Kind = "SelectiveDeployment"
)

// Service selects one service per server deployment request.
type Service string

// Services selected for deployment.
const (
	DNS    Service = "DNS"
	DHCPv4 Service = "DHCPv4"
	DHCPv6 Service = "DHCPv6"
	TFTP   Service = "TFTP"
)

// State is the server's deployment state. Unknown values remain readable, but
// Wait cannot treat them as evidence of either progress or success.
type State string

// Deployment task lifecycle states returned by BAM.
const (
	StatePending               State = "PENDING"
	StateQueued                State = "QUEUED"
	StateRunning               State = "RUNNING"
	StateCancelled             State = "CANCELLED"
	StateCancelling            State = "CANCELLING"
	StateCompleted             State = "COMPLETED"
	StateCompletedWithWarnings State = "COMPLETED_WITH_WARNINGS"
	StateFailed                State = "FAILED"
	StateUnknown               State = "UNKNOWN"
)

// Task is the read representation shared by deployment types. Date-time fields
// retain the server's text because BAM releases use different timestamp formats.
// Use Tasks.Document when fields beyond this projection are needed.
type Task struct {
	ID                 int64   `json:"id"`
	Type               Kind    `json:"type"`
	Service            Service `json:"service,omitempty"`
	State              State   `json:"state"`
	Status             string  `json:"status"`
	Message            string  `json:"message"`
	PercentComplete    int     `json:"percentComplete"`
	Method             string  `json:"method"`
	StartDateTime      string  `json:"startDateTime"`
	CompletionDateTime string  `json:"completionDateTime"`
}

// UnmarshalJSON accepts omitted service projections but rejects explicit
// null or empty service names for deployments of a specific service.
func (t *Task) UnmarshalJSON(data []byte) error {
	type plain Task
	var raw struct {
		plain
		Service json.RawMessage `json:"service"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	task := Task(raw.plain)
	if raw.Service != nil {
		if err := json.Unmarshal(raw.Service, &task.Service); err != nil {
			return err
		}
		if task.Service == "" && (task.Type == KindFull || task.Type == KindDifferential || task.Type == KindValidation) {
			return errors.New("deployment: invalid service in task")
		}
	}
	*t = task
	return nil
}

// Package govmodel holds the JSON shapes of the governance tables (sprint 7, US-7.1): the people of
// a RACI row and the approvals of a logged decision, shared by the ent schema and the service.
package govmodel

import (
	"time"

	"github.com/google/uuid"
)

// Approval is one approver's verdict on a logged decision.
type Approval struct {
	UserID   uuid.UUID `json:"user_id"`
	Decision string    `json:"decision"` // approve | reject
	Comment  string    `json:"comment,omitempty"`
	At       time.Time `json:"at"`
}

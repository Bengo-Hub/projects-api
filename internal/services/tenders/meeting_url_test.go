package tenders

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A meeting link is shown to everyone on the tender as a "Join" anchor, so anything but an
// https address is refused before the meeting is saved.
func TestScheduleMeetingRefusesNonHTTPSLinks(t *testing.T) {
	s := &Service{}
	for _, link := range []string{"javascript:alert(document.cookie)", "http://meet.example.com/x", "data:text/html,hi", "https://"} {
		_, err := s.ScheduleMeeting(context.Background(), uuid.New(), uuid.New(), ScheduleMeetingInput{
			Title: "Clarification meeting", ScheduledAt: time.Now(), MeetingURL: link,
		})
		var v ValidationError
		if !errors.As(err, &v) {
			t.Errorf("%q = %v, want a validation error", link, err)
		}
	}
}

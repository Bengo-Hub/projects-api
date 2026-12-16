// Package signoff holds what every signed decision shares: taking the approver's saved signature
// when they decide, and printing the decision as a PDF.
package signoff

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Bengo-Hub/httpware/richtext"
	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/signatures"
)

// Signatures keeps a fixed private copy of an approver's saved signature at sign-off and answers
// the image to print for a record (platform/signatures.Service, valid as a nil pointer). An empty
// Copy means none: the approval goes ahead unsigned.
type Signatures interface {
	Capture(ctx context.Context, tenantID, userID uuid.UUID) signatures.Copy
	ForRecord(ctx context.Context, tenantID, userID uuid.UUID, c signatures.Copy) []byte
}

// Capture is the user's signature copy for a decision they sign, or an empty Copy (sign is false,
// no service, no user, none saved). Call it before opening the transaction, so auth-api latency
// never holds a row lock.
func Capture(ctx context.Context, s Signatures, tenantID, userID uuid.UUID, sign bool) signatures.Copy {
	if !sign || s == nil || userID == uuid.Nil {
		return signatures.Copy{}
	}
	return s.Capture(ctx, tenantID, userID)
}

// Image is the PNG to print for a signed record; nil prints a blank line.
func Image(ctx context.Context, s Signatures, tenantID, userID uuid.UUID, c signatures.Copy) []byte {
	if s == nil {
		return nil
	}
	return s.ForRecord(ctx, tenantID, userID, c)
}

// Render renders a report as an A4 PDF through the shared reports module and returns it with its
// SHA-256. what names the document in errors.
func Render(r *reports.Report, what string) ([]byte, string, error) {
	pdf, _, err := reports.Generate(r, reports.FormatPDF)
	if err != nil {
		return nil, "", fmt.Errorf("render %s: %w", what, err)
	}
	sum := sha256.Sum256(pdf)
	return pdf, hex.EncodeToString(sum[:]), nil
}

// Paragraphs turns stored text (plain or sanitised rich text) into plain paragraphs.
func Paragraphs(s string) []string {
	if richtext.IsHTML(s) {
		s = richtext.PlainText(s)
	}
	out := []string{}
	for _, p := range strings.Split(s, "\n") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Label turns a status or kind code into words ("changes_requested" to "Changes requested").
func Label(code string) string {
	s := strings.ReplaceAll(code, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

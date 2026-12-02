package statusreports

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/richtext"
	"github.com/Bengo-Hub/reports"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/reportmodel"
)

// Branding is the tenant's name and colour on the PDF, resolved by the caller (best effort).
type Branding struct {
	TenantName   string
	PrimaryColor string
}

// TeamDoc is what the team's PDF of r shows: financials only for a reader with financial access,
// with the cost rating beside them.
func TeamDoc(r *ent.ProjectStatusReport, projectName string, acc Access) ClientView {
	v := ClientViewOf(r, projectName)
	v.RAGCost = r.RagCost
	v.Financials = nil
	if acc.Financials && r.Financials != nil {
		v.Financials = r.Financials
	}
	return v
}

// RenderPDF renders a report as an A4 PDF through the shared reports module and returns it with
// its SHA-256. draft marks a draft in the subtitle and the footer.
func RenderPDF(v ClientView, draft bool, b Branding) ([]byte, string, error) {
	pdf, _, err := reports.Generate(BuildPDF(v, draft, b), reports.FormatPDF)
	if err != nil {
		return nil, "", fmt.Errorf("render status report: %w", err)
	}
	sum := sha256.Sum256(pdf)
	return pdf, hex.EncodeToString(sum[:]), nil
}

var ragLabel = map[string]string{reportmodel.RAGGreen: "Green", reportmodel.RAGAmber: "Amber", reportmodel.RAGRed: "Red"}

func ragText(v string) string {
	if l, ok := ragLabel[v]; ok {
		return l
	}
	return "Not rated"
}

func dateText(s string) string {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return s
	}
	return reports.Date(t)
}

// BuildPDF maps a report to the shared report model.
func BuildPDF(v ClientView, draft bool, b Branding) *reports.Report {
	generated := time.Now().UTC()
	if v.PublishedAt != nil && !draft {
		generated = v.PublishedAt.UTC()
	}
	subtitle := v.ProjectName
	footer := "Status report " + v.ID.String()
	if draft {
		subtitle += " (draft, not published)"
		footer = "Draft status report " + v.ID.String()
	}
	r := &reports.Report{
		Title:        v.Title,
		Subtitle:     subtitle,
		TenantName:   b.TenantName,
		PrimaryColor: b.PrimaryColor,
		GeneratedAt:  generated,
		Meta: [][2]string{
			{"Project", v.ProjectName},
			{"Period", dateText(v.PeriodStart) + " to " + dateText(v.PeriodEnd)},
		},
		Footer: footer,
	}
	if s, err := time.Parse(time.DateOnly, v.PeriodStart); err == nil {
		r.PeriodFrom = s
	}
	if e, err := time.Parse(time.DateOnly, v.PeriodEnd); err == nil {
		r.PeriodTo = e
	}
	if v.Financials != nil && v.Financials.Currency != "" {
		r.Currency = v.Financials.Currency
	}
	k := v.KPIs
	r.Cards = []reports.Card{
		{Label: "Overall", Value: ragText(v.RAGOverall)},
		{Label: "Work complete", Value: fmt.Sprintf("%.0f%%", k.PercentComplete), Sub: fmt.Sprintf("%.0f%% planned", k.PercentPlanned)},
		{Label: "Milestones done", Value: fmt.Sprintf("%d of %d", k.MilestonesDone, k.MilestonesTotal)},
		{Label: "Open risks", Value: fmt.Sprint(k.OpenRisks), Sub: fmt.Sprintf("%d high", k.HighRisks)},
	}

	ratings := []reports.KV{
		{Label: "Overall", Value: ragText(v.RAGOverall), Bold: true, Rule: true},
		{Label: "Schedule", Value: ragText(v.RAGSchedule)},
		{Label: "Scope", Value: ragText(v.RAGScope)},
	}
	if v.RAGCost != "" || v.Financials != nil {
		ratings = append(ratings, reports.KV{Label: "Cost", Value: ragText(v.RAGCost)})
	}
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Status", Pairs: ratings})

	if paras := paragraphs(v.Narrative); len(paras) > 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Summary", Paragraphs: paras})
	}
	if len(v.Highlights) > 0 {
		hs := make([]string, len(v.Highlights))
		for i, h := range v.Highlights {
			hs[i] = "- " + h
		}
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Highlights", Paragraphs: hs})
	}

	if len(v.Milestones) > 0 {
		rows := make([][]reports.Cell, len(v.Milestones))
		for i, m := range v.Milestones {
			due := ""
			if m.TargetDate != nil {
				due = reports.Date(*m.TargetDate)
			}
			state := statusText(m.Status)
			if m.Overdue {
				state += ", overdue"
			}
			rows[i] = []reports.Cell{reports.Text(m.Name), reports.Text(due), reports.Text(state)}
		}
		r.Sections = append(r.Sections, reports.Section{
			Kind: reports.SectionTable, Title: "Milestones",
			Columns: []reports.Column{{Header: "Milestone", Weight: 4}, {Header: "Due", Weight: 1.4}, {Header: "Status", Weight: 1.8}},
			Rows:    rows,
		})
	}

	if len(v.Risks) > 0 {
		rows := make([][]reports.Cell, len(v.Risks))
		for i, rk := range v.Risks {
			rows[i] = []reports.Cell{reports.Text(rk.Title), reports.Text(fmt.Sprint(rk.Score)), reports.Text(statusText(rk.Status)),
				reports.Text(rk.OwnerName), reports.Text(rk.Mitigation)}
		}
		r.Sections = append(r.Sections, reports.Section{
			Kind: reports.SectionTable, Title: "Top risks", Note: "Score is likelihood times impact, out of 25.",
			Columns: []reports.Column{{Header: "Risk", Weight: 3}, {Header: "Score", Weight: 0.8, Align: "R"},
				{Header: "Status", Weight: 1.2}, {Header: "Owner", Weight: 1.6}, {Header: "Mitigation", Weight: 3}},
			Rows: rows,
		})
	}

	kpis := []reports.KV{
		{Label: "Tasks done", Value: fmt.Sprintf("%d of %d", k.TasksDone, k.TasksTotal)},
		{Label: "Tasks completed in the period", Value: fmt.Sprint(k.TasksCompletedInPeriod)},
		{Label: "Overdue tasks", Value: fmt.Sprint(k.TasksOverdue)},
		{Label: "Work complete", Value: fmt.Sprintf("%.1f%%", k.PercentComplete)},
		{Label: "Work planned by now", Value: fmt.Sprintf("%.1f%%", k.PercentPlanned)},
	}
	if k.ScheduleIndex != nil {
		kpis = append(kpis, reports.KV{Label: "Schedule index", Value: fmt.Sprintf("%.2f", *k.ScheduleIndex)})
	}
	kpis = append(kpis,
		reports.KV{Label: "Milestones overdue", Value: fmt.Sprint(k.MilestonesOverdue)},
		reports.KV{Label: "Change requests waiting", Value: fmt.Sprint(k.PendingChanges)},
	)
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Key figures", Pairs: kpis})

	if f := v.Financials; f != nil {
		var pairs []reports.KV
		if f.TreasuryError != "" {
			pairs = []reports.KV{{Label: "Financials", Value: "Not available when this report was filled"}}
		} else {
			pairs = []reports.KV{
				{Label: "Budget at completion", Value: reports.Amount(f.BAC)},
				{Label: "Actual cost", Value: reports.Amount(f.AC)},
				{Label: "Earned value", Value: reports.Amount(f.EV)},
				{Label: "Estimate at completion", Value: reports.Amount(f.EAC)},
				{Label: "Variance at completion", Value: reports.Amount(f.VAC)},
				{Label: "Cost index", Value: fmt.Sprintf("%.2f", f.CPI)},
				{Label: "Budget spent", Value: fmt.Sprintf("%.1f%%", f.PercentSpent)},
				{Label: "Committed", Value: reports.Amount(f.Committed)},
				{Label: "Invoiced", Value: reports.Amount(f.Revenue)},
				{Label: "Margin", Value: reports.Amount(f.Margin), Bold: true, Rule: true},
			}
		}
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Financials", Pairs: pairs})
	}
	return r
}

// statusText turns a status code into words ("ready_for_review" to "ready for review").
func statusText(s string) string { return strings.ReplaceAll(s, "_", " ") }

// blockEnd splits sanitised rich text into its blocks: a paragraph, heading, quote or list item
// ends at its closing tag, and a line break ends a line. A list item is marked so it prints as a
// bullet.
var blockEnd = regexp.MustCompile(`(?i)</(p|h[1-6]|blockquote|pre|div)>|<br\s*/?>|</li>`)
var listItem = regexp.MustCompile(`(?i)<li[^>]*>`)

// paragraphs turns the sanitised narrative into plain paragraphs for the PDF (richtext.PlainText
// folds everything onto one line, so each block is folded on its own).
func paragraphs(html string) []string {
	if !richtext.IsHTML(html) {
		out := []string{}
		for _, p := range strings.Split(html, "\n") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	marked := listItem.ReplaceAllString(html, "<li>\x01")
	out := []string{}
	for _, block := range blockEnd.Split(marked, -1) {
		bullet := strings.Contains(block, "\x01")
		text := richtext.PlainText(strings.ReplaceAll(block, "\x01", ""))
		if text == "" {
			continue
		}
		if bullet {
			text = "- " + text
		}
		out = append(out, text)
	}
	return out
}

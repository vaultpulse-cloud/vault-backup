package githubbackup

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

func readinessStatusRank(status string) int {
	switch status {
	case "needs_attention":
		return 0
	case "not_verified":
		return 1
	case "meets_policy":
		return 2
	default:
		return 3
	}
}

func orderedReadinessRepositories(repositories []ReadinessRepository) []ReadinessRepository {
	ordered := append([]ReadinessRepository(nil), repositories...)
	count := func(repository ReadinessRepository, status string) int {
		total := 0
		for _, check := range repository.Checks {
			if check.Status == status {
				total++
			}
		}
		return total
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		for _, status := range []string{"needs_attention", "not_verified"} {
			a, b := count(ordered[i], status), count(ordered[j], status)
			if a != b {
				return a > b
			}
		}
		return strings.ToLower(ordered[i].FullName) < strings.ToLower(ordered[j].FullName)
	})
	for i := range ordered {
		ordered[i].Checks = append([]ReadinessCheck(nil), ordered[i].Checks...)
		sort.SliceStable(ordered[i].Checks, func(a, b int) bool {
			left, right := ordered[i].Checks[a], ordered[i].Checks[b]
			if readinessStatusRank(left.Status) != readinessStatusRank(right.Status) {
				return readinessStatusRank(left.Status) < readinessStatusRank(right.Status)
			}
			return strings.ToLower(left.Title) < strings.ToLower(right.Title)
		})
	}
	return ordered
}

func ReadinessPDF(report *ReadinessAssessment) ([]byte, error) {
	font, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		return nil, fmt.Errorf("parse report font: %w", err)
	}
	text := func(value string) string {
		var out strings.Builder
		for _, r := range value {
			if r == '\n' || r == '\t' {
				out.WriteRune(r)
				continue
			}
			glyph, glyphErr := font.GlyphIndex(nil, r)
			if unicode.IsControl(r) || glyphErr != nil || glyph == 0 {
				fmt.Fprintf(&out, "[U+%04X]", r)
			} else {
				out.WriteRune(r)
			}
		}
		return out.String()
	}
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(16, 28, 16)
	pdf.SetAutoPageBreak(true, 18)
	pdf.AddUTF8FontFromBytes("report", "", goregular.TTF)
	pdf.AddUTF8FontFromBytes("report", "B", gobold.TTF)
	pdf.SetFont("report", "", 10)
	pdf.SetTitle("Vault Backup GitHub backup readiness assessment", true)
	pdf.SetAuthor("Vault Backup", true)
	pdf.SetCreationDate(report.GeneratedAt)
	pdf.AliasNbPages("")
	pdf.SetHeaderFunc(func() {
		pdf.SetY(10)
		pdf.SetTextColor(79, 70, 229)
		pdf.SetFont("report", "B", 12)
		pdf.CellFormat(90, 7, "VAULTPULSE", "", 0, "L", false, 0, "")
		pdf.SetFont("report", "", 8)
		pdf.SetTextColor(100, 116, 139)
		pdf.CellFormat(0, 7, "GITHUB BACKUP READINESS", "", 1, "R", false, 0, "")
		pdf.SetDrawColor(226, 232, 240)
		pdf.Line(16, 21, 194, 21)
		pdf.SetY(28)
	})
	pdf.SetFooterFunc(func() {
		pdf.SetY(-13)
		pdf.SetFont("report", "", 8)
		pdf.SetTextColor(100, 116, 139)
		pdf.CellFormat(0, 5, fmt.Sprintf("Vault Backup | Readiness, not certification | Page %d/{nb}", pdf.PageNo()), "", 0, "C", false, 0, "")
	})
	line := func(value string) {
		pdf.SetFont("report", "", 10)
		pdf.SetTextColor(51, 65, 85)
		pdf.MultiCell(0, 5, text(value), "", "L", false)
		pdf.Ln(2)
	}
	heading := func(value string) {
		if pdf.GetY() > 245 {
			pdf.AddPage()
		}
		pdf.SetTextColor(15, 23, 42)
		pdf.SetFont("report", "B", 13)
		pdf.MultiCell(0, 7, text(value), "", "L", false)
		pdf.Ln(2)
	}
	statusColor := func(status string) {
		switch status {
		case "needs_attention":
			pdf.SetTextColor(161, 98, 7)
		case "not_verified":
			pdf.SetTextColor(71, 85, 105)
		case "meets_policy":
			pdf.SetTextColor(4, 120, 87)
		default:
			pdf.SetTextColor(100, 116, 139)
		}
	}
	repositories := orderedReadinessRepositories(report.Repositories)
	pdf.AddPage()
	pdf.SetFont("report", "B", 25)
	pdf.SetTextColor(15, 23, 42)
	pdf.MultiCell(0, 11, "Backup readiness\nEvidence report", "", "L", false)
	pdf.Ln(4)
	heading(report.WorkspaceName)
	line(fmt.Sprintf("%d selected repositories | %d-day assessment window", len(repositories), report.Policy.WindowDays))
	line("Generated (UTC): " + report.GeneratedAt.UTC().Format("2006-01-02 15:04:05"))
	line("Evidence window (UTC): " + report.PeriodStart.UTC().Format("2006-01-02 15:04:05") + " through " + report.GeneratedAt.UTC().Format("2006-01-02 15:04:05"))
	heading("Executive summary")
	y := pdf.GetY()
	for index, item := range []struct {
		label, status string
		count         int
	}{
		{"Needs attention", "needs_attention", report.Counts.NeedsAttention},
		{"Not verified", "not_verified", report.Counts.NotVerified},
		{"Meets policy", "meets_policy", report.Counts.MeetsPolicy},
		{"Not applicable", "not_applicable", report.Counts.NotApplicable},
	} {
		x := 16 + float64(index)*45
		pdf.SetFillColor(248, 250, 252)
		pdf.Rect(x, y, 43, 25, "F")
		pdf.SetXY(x+3, y+3)
		pdf.SetFont("report", "B", 20)
		statusColor(item.status)
		pdf.CellFormat(37, 10, fmt.Sprint(item.count), "", 1, "L", false, 0, "")
		pdf.SetXY(x+3, y+15)
		pdf.SetFont("report", "", 9)
		pdf.CellFormat(37, 6, item.label, "", 0, "L", false, 0, "")
	}
	pdf.SetXY(16, y+30)
	line("Check counts, not a compliance score. Repositories and findings are ordered by needs attention first, then evidence gaps, then name.")
	heading("Assessment policy")
	line(fmt.Sprintf("Maximum snapshot age: %d hours\nMinimum configured retention: %d days\nMinimum terminal-run success rate: %.2f%%",
		report.Policy.MaxBackupAgeHours, report.Policy.MinimumRetentionDays, report.Policy.MinimumSuccessRate))
	heading("How to read this report")
	line("Needs attention: take action on the recorded finding. Not verified: evidence is absent, stale or insufficient. Meets policy: recorded evidence meets your selected target. Not applicable: outside the assessed control scope.")
	line(report.Disclaimer)
	line("Report ID: " + report.ID + fmt.Sprintf(" | Schema version: %d", report.Version))

	pdf.AddPage()
	heading("Repository overview")
	line("Priority order: most checks needing attention, then most unverified checks, then repository name. Click a repository to jump to its detailed evidence. Long names are shortened in this overview only.")
	tableHeader := func() {
		pdf.SetFillColor(15, 23, 42)
		pdf.SetTextColor(255, 255, 255)
		pdf.SetFont("report", "B", 9)
		for _, column := range []struct {
			width float64
			label string
		}{{94, "Repository"}, {28, "Attention"}, {28, "Unverified"}, {28, "Meets"}} {
			pdf.CellFormat(column.width, 9, column.label, "", 0, "L", true, 0, "")
		}
		pdf.Ln(9)
	}
	tableHeader()
	links := make([]int, len(repositories))
	for index, repository := range repositories {
		links[index] = pdf.AddLink()
		pdf.SetFont("report", "", 9)
		name := text(repository.FullName)
		nameLines := pdf.SplitText(name, 88)
		if len(nameLines) > 6 {
			nameLines = append(nameLines[:5], "[full name in details]")
			name = strings.Join(nameLines, "\n")
		}
		height := float64(len(nameLines))*5 + 6
		if pdf.GetY()+height > 277 {
			pdf.AddPage()
			tableHeader()
		}
		x, y := pdf.GetX(), pdf.GetY()
		pdf.SetFillColor(248, 250, 252)
		if index%2 == 0 {
			pdf.Rect(x, y, 178, height, "F")
		}
		pdf.SetTextColor(79, 70, 229)
		pdf.SetXY(x+3, y+3)
		pdf.MultiCell(88, 5, name, "", "L", false)
		pdf.Link(x, y, 94, height, links[index])
		counts := map[string]int{}
		for _, check := range repository.Checks {
			counts[check.Status]++
		}
		for column, status := range []string{"needs_attention", "not_verified", "meets_policy"} {
			pdf.SetXY(x+94+float64(column)*28, y+3)
			statusColor(status)
			pdf.CellFormat(28, 5, fmt.Sprint(counts[status]), "", 0, "L", false, 0, "")
		}
		pdf.SetXY(x, y+height)
	}
	for index, repository := range repositories {
		pdf.AddPage()
		pdf.SetLink(links[index], -1, -1)
		line(fmt.Sprintf("REPOSITORY %02d / %02d", index+1, len(repositories)))
		heading(repository.FullName)
		line("GitHub account: " + repository.AccountLogin + " | Repository ID: " + repository.ID)
		if len(repository.Checks) == 0 {
			line("No checks recorded for this repository.")
		}
		for _, check := range repository.Checks {
			// Keep ordinary findings together; oversized evidence can still flow
			// across pages rather than being clipped or shrunk to unreadable text.
			pdf.SetFont("report", "B", 13)
			height := float64(len(pdf.SplitText(text(check.Title), 178)))*7 + 15
			pdf.SetFont("report", "", 10)
			for _, value := range []string{"Evidence: " + check.Evidence, "Action / review: " + check.Recommendation, "Indicative framework references: " + strings.Join(check.Frameworks, "; ")} {
				height += float64(len(pdf.SplitText(text(value), 178)))*5 + 2
			}
			if pdf.GetY()+height > 277 && pdf.GetY() > 60 {
				pdf.AddPage()
			}
			pdf.SetDrawColor(226, 232, 240)
			pdf.Line(16, pdf.GetY(), 194, pdf.GetY())
			pdf.Ln(4)
			pdf.SetFont("report", "B", 9)
			statusColor(check.Status)
			pdf.CellFormat(0, 6, strings.ToUpper(strings.ReplaceAll(check.Status, "_", " ")), "", 1, "L", false, 0, "")
			heading(check.Title)
			line("Evidence: " + check.Evidence)
			line("Action / review: " + check.Recommendation)
			pdf.SetFont("report", "", 8)
			pdf.SetTextColor(100, 116, 139)
			pdf.MultiCell(0, 4, text("Indicative framework references: "+strings.Join(check.Frameworks, "; ")), "", "L", false)
			pdf.Ln(5)
		}
	}
	pdf.AddPage()
	heading("Scope, evidence limitations and interpretation")
	line(report.Disclaimer)
	for _, limitation := range report.Limitations {
		line("- " + limitation)
	}
	line("This PDF is rendered from the saved assessment, not recalculated from current settings. Unsupported font characters are shown as [U+XXXX]; the original names are preserved in the saved JSON assessment.")
	var output bytes.Buffer
	if err := pdf.Output(&output); err != nil {
		return nil, fmt.Errorf("render readiness PDF: %w", err)
	}
	return output.Bytes(), nil
}

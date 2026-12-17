package codegen

// The note about the previous runs and the files already changed on the branch
// of a task (FTR.HMR.DEV-0004 R21): the agent reads .hammurapi/previous.md
// instead of exploring the whole repository from scratch.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/GreenOnGrey/hammurapi-core/internal/cycledata"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
)

const (
	previousSummaryMax = 6000
	previousFilesMax   = 200
)

// previousNote builds .hammurapi/previous.md: the last successful run of the
// service, the last failed attempt, and the files changed on the branch.
func (c *Code) previousNote(ctx context.Context, p git.Provider, token string, t *cycledata.Task, d *Description) string {
	var done, failed *cycledata.Task
	var doneRes, failedRes Result
	if c.Pool != nil && t.FeatureID != nil {
		tasks, err := cycledata.New(c.Pool).FeatureTasks(ctx, *t.FeatureID)
		if err != nil {
			slog.WarnContext(ctx, "the tasks of the feature are not read for the previous note", "feature", t.FeatureID, "err", err)
		} else {
			for i := range tasks {
				x := tasks[i]
				if x.ID == t.ID || x.ServiceID != t.ServiceID || x.CreatedAt.After(t.CreatedAt) {
					continue
				}
				if x.Status != "succeeded" && x.Status != "failed" || len(x.Result) == 0 {
					continue
				}
				var r Result
				if json.Unmarshal(x.Result, &r) != nil {
					continue
				}
				xc := x
				if x.Status == "succeeded" && done == nil {
					done, doneRes = &xc, r
				}
				if x.Status == "failed" && failed == nil {
					failed, failedRes = &xc, r
				}
				if done != nil && failed != nil {
					break
				}
			}
		}
	}
	pr := d.Input.PRNumber
	if pr == 0 && done != nil {
		pr = doneRes.PRNumber
	}
	var files []git.ChangedFile
	if pr > 0 && p != nil {
		var err error
		files, err = p.PRChangedFiles(ctx, token, pr)
		if err != nil {
			slog.WarnContext(ctx, "the files of the PR are not read for the previous note", "pr", pr, "err", err)
		}
	}
	if done == nil && failed == nil && len(files) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Previous runs and the current branch\n")
	if pr > 0 {
		fmt.Fprintf(&b, "\nPR: #%d. Branch: %s.\n", pr, d.Branch)
		if len(files) > 0 {
			b.WriteString("\nFiles changed on this branch:\n")
			for i, f := range files {
				if i >= previousFilesMax {
					fmt.Fprintf(&b, "- … and %d more\n", len(files)-i)
					break
				}
				fmt.Fprintf(&b, "- %s\n", f.Path)
			}
		}
	}
	if done != nil {
		fmt.Fprintf(&b, "\n## Last successful run %s\n", done.ID)
		if s := strings.TrimSpace(doneRes.Summary); s != "" {
			fmt.Fprintf(&b, "\nSummary:\n%s\n", runePrefix(s, previousSummaryMax))
		}
		if len(doneRes.Requirements) > 0 {
			fmt.Fprintf(&b, "\nRequirements mentioned: %s\n", strings.Join(doneRes.Requirements, ", "))
		}
		if len(doneRes.TestCases) > 0 {
			fmt.Fprintf(&b, "Test cases written: %s\n", strings.Join(doneRes.TestCases, ", "))
		}
		if plan := strings.TrimSpace(doneRes.Plan); plan != "" {
			fmt.Fprintf(&b, "\nPlan:\n%s\n", runePrefix(plan, previousSummaryMax))
		}
	}
	if failed != nil {
		fmt.Fprintf(&b, "\n## Last failed attempt %s\n", failed.ID)
		errText := failedRes.Error
		if errText == "" && failed.Error != nil {
			errText = *failed.Error
		}
		if errText != "" {
			fmt.Fprintf(&b, "\nError: %s\n", runePrefix(errText, previousSummaryMax))
		}
		if s := strings.TrimSpace(failedRes.Summary); s != "" {
			fmt.Fprintf(&b, "\nSummary before the failure:\n%s\n", runePrefix(s, previousSummaryMax))
		}
	}
	if strings.Count(b.String(), "\n") <= 1 {
		return ""
	}
	b.WriteString("\nUse this note together with the current code of the branch; do not explore again what it already describes.\n")
	return b.String()
}

package main

// omni eval — run scenario evals (evals/*.json) against the configured
// provider and score the scripted checks. The regression gate for harness
// changes; the same scenarios replay under any adapter/model.

import (
	stdctx "context"
	"flag"
	"fmt"
	"os"

	"omni-harness/internal/eval"
)

func evalCmd(args []string) error {
	c := loadConfig()
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	dir := fs.String("dir", "evals", "directory containing scenario *.json files")
	only := fs.String("only", "", "run only the scenario with this name")
	keep := fs.Bool("keep", false, "keep eval workspaces for debugging (paths printed)")
	workRoot := fs.String("workroot", "", "root directory for scenario workspaces (default: system temp, falling back to .omni/tmp)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	model, err := resolveModel(c)
	if err != nil {
		return err
	}
	c.Model = model

	scs, err := eval.Load(*dir)
	if err != nil {
		return err
	}

	passed := 0
	for _, sc := range scs {
		if *only != "" && sc.Name != *only {
			continue
		}
		fmt.Printf("▸ %s — %s\n", sc.Name, sc.Description)
		res := eval.Run(stdctx.Background(), sc, eval.Opts{
			Provider:    newProvider(c),
			MaxSteps:    c.maxSteps,
			WorkRoot:    *workRoot,
			KeepWorkDir: *keep,
		})
		for _, cr := range res.Checks {
			mark := "✓"
			if !cr.Pass {
				mark = "✗"
			}
			fmt.Printf("   %s %-16s %s\n", mark, cr.Check.Type, cr.Detail)
		}
		if res.Error != "" {
			fmt.Printf("   ⚠ run error: %s\n", res.Error)
		}
		fmt.Printf("   %s  %d steps, %d/%d tokens, %dms%s\n\n",
			map[bool]string{true: "PASS", false: "FAIL"}[res.Pass],
			res.Steps, res.TokensIn, res.TokensOut, res.DurationMS,
			workDirNote(res.WorkDir, *keep))
		if res.Pass {
			passed++
		}
	}
	fmt.Printf("eval: %d/%d passed\n", passed, len(scs))
	if passed != len(scs) {
		os.Exit(1)
	}
	return nil
}

func workDirNote(dir string, keep bool) string {
	if keep && dir != "" {
		return "  (workspace kept: " + dir + ")"
	}
	return ""
}

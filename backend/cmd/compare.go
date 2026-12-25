package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sachin-handiekar/HeapBuddy/internal/api"
	"github.com/sachin-handiekar/HeapBuddy/internal/pipeline"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

var (
	compareJSON    bool
	compareRows    int
	compareTempDir string
)

var compareCmd = &cobra.Command{
	Use:   "compare [earlier-dump] [later-dump]",
	Short: "Show what grew between two heap dumps",
	Long: `Compare two heap dumps of an application and show what grew, and what holds it.
Only live objects count; garbage that was not yet collected is left out.

Example:
  heapbuddy compare before.hprof after.hprof
  heapbuddy compare before.hprof after.hprof --json`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		var dumps [2]*api.Bundle
		for i, path := range args {
			info, err := os.Stat(path)
			if err != nil {
				return fmt.Errorf("cannot access %q: %w", path, err)
			}
			if info.IsDir() {
				return fmt.Errorf("%q is a directory, expected a .hprof file", path)
			}
			logf("Analyzing heap dump: %s (%s)\n", path, formatBytes(info.Size()))
			stats, report, err := pipeline.AnalyzeFile(path, pipeline.Options{TempDir: compareTempDir})
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			dumps[i] = api.BuildBundle(filepath.Base(path), info.Size(), path, nil, false, false, stats, report)
		}
		c := api.Compare(dumps[0], dumps[1])
		if compareJSON {
			out, err := json.MarshalIndent(c, "", "  ")
			if err != nil {
				return fmt.Errorf("marshaling JSON: %w", err)
			}
			fmt.Println(string(out))
			return nil
		}
		printComparison(c)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(compareCmd)
	compareCmd.Flags().BoolVar(&compareJSON, "json", false, "Output the comparison as JSON")
	compareCmd.Flags().IntVar(&compareRows, "max-rows", 10, "Maximum number of owners and of classes to display")
	compareCmd.Flags().StringVar(&compareTempDir, "temp-dir", envStr("HEAPBUDDY_TEMP_DIR", ""), "Directory for the working files of large dumps (default: OS temp dir)")
}

// formatChange formats the difference between two sizes, with its sign.
func formatChange(from, to int64) string {
	if to < from {
		return "-" + formatBytes(from-to)
	}
	return "+" + formatBytes(to-from)
}

func ownerName(k types.OwnerKey) string {
	if k.IsClass {
		return "static fields of " + k.ClassName
	}
	return k.ClassName
}

func printComparison(c *api.Comparison) {
	printHeading("LIVE HEAP")
	fmt.Printf("  %s -> %s (%s), %d -> %d objects\n", formatBytes(c.BaseBytes), formatBytes(c.CurrentBytes),
		formatChange(c.BaseBytes, c.CurrentBytes), c.BaseObjects, c.CurrentObjects)
	for _, n := range c.Notes {
		fmt.Printf("  NOTE: %s\n", n)
	}

	printHeading("WHAT HOLDS THE GROWTH (by retained size)")
	shown := 0
	for _, o := range c.Owners {
		if shown == compareRows || o.CurrentBytes <= o.BaseBytes {
			break
		}
		shown++
		fmt.Printf("  %9s  %s  (%s -> %s, count %d -> %d)\n", formatChange(o.BaseBytes, o.CurrentBytes), ownerName(o.OwnerKey),
			formatBytes(o.BaseBytes), formatBytes(o.CurrentBytes), o.BaseCount, o.CurrentCount)
		for _, s := range o.Path {
			fmt.Printf("  %9s    > %s  (count %d -> %d)\n", formatChange(s.BaseBytes, s.CurrentBytes), ownerName(s.OwnerKey), s.BaseCount, s.CurrentCount)
		}
	}
	if shown == 0 {
		fmt.Printf("  Nothing grew.\n")
	}

	printHeading("CLASSES THAT GREW (by the size of their own instances)")
	shown = 0
	for _, r := range c.Classes {
		if shown == compareRows || r.CurrentBytes <= r.BaseBytes {
			break
		}
		shown++
		fmt.Printf("  %9s  %s  (count %d -> %d)\n", formatChange(r.BaseBytes, r.CurrentBytes), r.ClassName, r.BaseInstances, r.CurrentInstances)
	}
	if shown == 0 {
		fmt.Printf("  None.\n")
	}
}

package cmd

import (
	"fmt"
	"os"

	"github.com/linanwx/nagobot/provider"
	"github.com/spf13/cobra"
)

var countTokensCmd = &cobra.Command{
	Use:     "count-tokens <file>...",
	Short:   "Print the estimated token count of each file",
	GroupID: "internal",
	Args:    cobra.MinimumNArgs(1),
	RunE:    runCountTokens,
}

func init() {
	rootCmd.AddCommand(countTokensCmd)
}

// runCountTokens prints "<tokens> <path>" per file, using the same tokenizer
// the context budget uses, so a size rule written in tokens means the same
// thing in every language.
func runCountTokens(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	for _, path := range args {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%d %s\n", provider.EstimateTextTokens(string(data)), path)
	}
	return nil
}

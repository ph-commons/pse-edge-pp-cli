// Copyright 2026 Nestor G Pestelos Jr and contributors. Licensed under Apache-2.0. See LICENSE.
package cli

import (
	"fmt"
	"github.com/spf13/cobra"
)

func newImportCmd(_ *rootFlags) *cobra.Command {
	reject := func(*cobra.Command, []string) error {
		return usageErr(fmt.Errorf("import is retired: PSE EDGE has no supported create/upsert import endpoint; use the quote, quotation-report or filings commands to retrieve data"))
	}
	return &cobra.Command{
		Use: "import", Hidden: true, DisableFlagParsing: true,
		Annotations: map[string]string{"pp:retired": "true", "mcp:hidden": "true"},
		// Reject before persistent pre-run, input reads or client initialization.
		Args: reject, RunE: reject,
	}
}

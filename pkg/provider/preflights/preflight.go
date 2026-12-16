package preflights

import (
	"fmt"

	"github.com/pluralsh/plural-cli/pkg/utils"
)

type Preflight struct {
	Name     string
	Callback func() error
	Quotas   QuotaCheck
}

func (pf *Preflight) Validate() error {
	utils.Highlight("Executing preflight check: %s ", pf.Name)
	if err := pf.Callback(); err != nil {
		fmt.Printf("\nPreflight check %q failed: %s\n", pf.Name, err.Error())
		return err
	}

	utils.Success("\u2713\n")
	return nil
}

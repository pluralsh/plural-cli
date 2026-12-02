package pr

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
)

// validateRegexes compiles every regular expression the updates will use, rendered the way applying them renders
// them, so an invalid one fails the template before any file is written, with an error naming the field and the
// pattern. Compiling them lazily, per file, let an invalid one fail halfway through, after earlier files had changed.
func validateRegexes(updates *UpdateSpec, ctx map[string]interface{}) error {
	if updates == nil {
		return nil
	}

	var errs []error
	check := func(field, rx string) {
		if _, err := regexp.Compile(rx); err != nil {
			errs = append(errs, regexError(field, rx, err))
		}
	}
	for i, replacement := range updates.RegexReplacements {
		check(fmt.Sprintf("updates.regexReplacements[%d].regex", i), renderRegex(replacement.Regex, ctx))
	}
	for i, file := range updates.Files {
		check(fmt.Sprintf("updates.files[%d]", i), renderRegex(file, ctx))
	}
	for i, rx := range updates.Regexes {
		check(fmt.Sprintf("updates.regexes[%d]", i), rx)
	}
	return errors.Join(errs...)
}

// renderRegex templates a regular expression the way applying it does: one whose template doesn't render is used as
// written.
func renderRegex(rx string, ctx map[string]interface{}) string {
	res, err := templateReplacement([]byte(rx), ctx)
	if err != nil {
		return rx
	}
	return string(res)
}

func regexError(field, rx string, err error) error {
	var se *syntax.Error
	if errors.As(err, &se) {
		return fmt.Errorf("%s %q isn't a valid regular expression: %s", field, rx, se.Code)
	}
	return fmt.Errorf("%s %q isn't a valid regular expression: %w", field, rx, err)
}

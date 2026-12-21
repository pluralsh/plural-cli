package up

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

func validateClusterName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("cluster name is required")
	}
	if len(name) > 15 {
		return fmt.Errorf("cluster name must be at most 15 characters")
	}
	// Matches utils.ValidateAlphaNumeric used by provider init.
	if len(name) < 2 || name[0] < 'a' || name[0] > 'z' {
		return fmt.Errorf("cluster name must start with a lowercase letter")
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return fmt.Errorf("cluster name must be lowercase alphanumeric with hyphens")
	}
	return nil
}

// ValidateProviderForm checks required self-hosted provider fields.
func ValidateProviderForm(providerID string, values map[string]string) error {
	for _, field := range ProviderFormFields(providerID) {
		if err := field.Validate(values[field.Key]); err != nil {
			return err
		}
	}
	return nil
}

// ProviderFields drops self-hosted Console settings when Plural hosts the Console.
func (f Flow) ProviderFields(fields []FormField) []FormField {
	if !f.Cloud {
		return fields
	}
	return slices.DeleteFunc(slices.Clone(fields), func(field FormField) bool {
		return field.Key == "database" || field.Key == "domain"
	})
}

// validateKubeconfig checks the same path the workspace writer will read.
func validateKubeconfig(path string) error {
	file, err := KubeconfigPath(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	stat, err := os.Stat(file)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() == 0 {
		return fmt.Errorf("choose a readable, non-empty kubeconfig file")
	}
	f, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("cannot read the kubeconfig file. Check its permissions")
	}
	return f.Close()
}

// Validate checks a single value so the wizard can focus the invalid field.
func (field FormField) Validate(value string) error {
	value = strings.TrimSpace(value)
	if field.Required && value == "" {
		return fmt.Errorf("%s is required", field.Label)
	}
	switch field.Key {
	case "kubeconfig":
		return validateKubeconfig(value)
	case "cluster":
		return validateClusterName(value)
	}
	return nil
}

// Package suite parses and executes individual test cases.
package suite

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"sigs.k8s.io/yaml"

	"github.com/ipaqsa/kube2e/internal/engine/action"
	"github.com/ipaqsa/kube2e/internal/engine/step"
)

const caseAnnotation = "testing.kube2e.io/case"

// caseValidator is a shared validator instance configured to use yaml field names.
var caseValidator = func() *validator.Validate {
	v := validator.New()
	v.RegisterStructValidation(validateStepTargets, step.Step{})
	v.RegisterTagNameFunc(func(fld reflect.StructField) string {
		name := fld.Tag.Get("yaml")
		if name == "" || name == "-" {
			return fld.Name
		}

		return strings.SplitN(name, ",", 2)[0]
	})

	return v
}()

// validateStepTargets restricts list targets to wait and assert and pod selectors to logs and exec.
func validateStepTargets(sl validator.StructLevel) {
	st, ok := sl.Current().Interface().(step.Step)
	if !ok {
		return
	}

	checkRead := func(name string, target action.Target) {
		if target.Object == "" && target.APIVersion == "" {
			sl.ReportError("", name+".target.apiVersion", "", "required", "")
		}
	}

	if st.Wait != nil {
		checkRead("wait", st.Wait.Target)
	}

	if st.Assert != nil {
		checkRead("assert", st.Assert.Target)
	}

	if st.Logs != nil && st.Logs.Target.APIVersion != "" {
		sl.ReportError(st.Logs.Target.APIVersion, "logs.target.apiVersion", "", "excluded", "")
	}

	if st.Exec != nil && st.Exec.Target.APIVersion != "" {
		sl.ReportError(st.Exec.Target.APIVersion, "exec.target.apiVersion", "", "excluded", "")
	}

	if st.Patch != nil && st.Patch.Target.Object == "" {
		sl.ReportError("", "patch.target.object", "", "required", "")
	}

	if st.Delete != nil && st.Delete.Target.Object == "" {
		sl.ReportError("", "delete.target.object", "", "required", "")
	}
}

// Case holds the parsed contents of a case YAML file, including all steps to execute.
type Case struct {
	Path string `yaml:"path" json:"path"`

	// Version identifies the case schema version. Must equal "v1".
	Version string `yaml:"version" json:"version" validate:"required,eq=v1"`

	Name        string `yaml:"name"        json:"name"        validate:"required"`
	Description string `yaml:"description" json:"description"`

	// Tags are arbitrary labels used for filtering via --tags.
	// The case is skipped unless at least one of its tags matches the requested tags.
	Tags []string `yaml:"tags" json:"tags"`

	// Objects maps a resource name to its template base-filename (without .yaml).
	// The key becomes the Kubernetes object name injected into every render.
	// Steps reference an entry by name; Ensure is the only action that uses Values.
	Objects map[string]string `yaml:"objects" json:"objects"`

	Hooks Hooks        `yaml:"hooks"  json:"hooks"`
	Steps []*step.Step `yaml:"steps"  json:"steps"  validate:"dive"`
}

// Hooks holds case-level steps that run before and after every case step.
type Hooks struct {
	BeforeEach []*step.Step `yaml:"beforeEach" json:"beforeEach" validate:"dive"`
	AfterEach  []*step.Step `yaml:"afterEach"  json:"afterEach"  validate:"dive"`
}

// parseCaseFile reads and validates a case configuration from disk.
func parseCaseFile(path string) (*Case, error) {
	content, err := os.ReadFile(path) //nolint:gosec // path comes from trusted test configuration, not user input
	if err != nil {
		return nil, fmt.Errorf("read case file: %w", err)
	}

	tc := new(Case)
	if err = yaml.UnmarshalStrict(content, tc); err != nil {
		return nil, fmt.Errorf("unmarshal case file: %w", err)
	}

	if err = caseValidator.Struct(tc); err != nil {
		if verrs, ok := errors.AsType[validator.ValidationErrors](err); ok {
			return nil, fmt.Errorf("invalid case: %s", formatValidationErrors(verrs))
		}

		return nil, fmt.Errorf("validate case: %w", err)
	}

	tc.Path = path

	return tc, nil
}

// formatValidationErrors converts validation errors into a human-readable string
// using yaml field names that match what the user writes in their case files.
func formatValidationErrors(errs validator.ValidationErrors) string {
	msgs := make([]string, 0, len(errs))
	for _, e := range errs {
		// Drop the embedded actionOptions segment so paths read target.object.
		field := strings.ReplaceAll(strings.TrimPrefix(e.Namespace(), "Case."), "actionOptions.", "")

		var msg string

		switch e.Tag() {
		case "required":
			msg = field + ": required"
		case "required_without":
			msg = field + ": required when " + e.Param() + " is not set"
		case "required_with":
			msg = field + ": required when " + e.Param() + " is set"
		case "excluded_with":
			msg = field + ": must not be set together with " + e.Param()
		case "eq":
			msg = field + ": must equal " + e.Param()
		case "min":
			msg = field + ": must have at least " + e.Param() + " item(s)"
		default:
			msg = field + ": " + e.Tag()
		}

		msgs = append(msgs, msg)
	}

	return strings.Join(msgs, "; ")
}

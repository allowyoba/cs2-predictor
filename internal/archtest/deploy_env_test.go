package archtest

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestDeployWorkflowPassesEveryAnsibleEnvVar checks that each lookup('env', 'NAME') in
// the deployment template has a matching workflow env entry.
//
// Derive the list from the template so new settings can't silently reach the deployed
// .env as empty.
func TestDeployWorkflowPassesEveryAnsibleEnvVar(t *testing.T) {
	root := moduleRoot(t)

	ansibleTemplate, err := os.ReadFile(filepath.Join(root, "ansible/roles/application_deploy/tasks/main.yml"))
	if err != nil {
		t.Fatal(err)
	}
	lookupPattern := regexp.MustCompile(`lookup\('env',\s*'([A-Z0-9_]+)'\)`)
	matches := lookupPattern.FindAllStringSubmatch(string(ansibleTemplate), -1)
	if len(matches) == 0 {
		t.Fatal("found no lookup('env', ...) references in application_deploy's .env template — did it move or get rewritten?")
	}
	required := make(map[string]bool, len(matches))
	for _, m := range matches {
		required[m[1]] = true
	}

	deployWorkflow, err := os.ReadFile(filepath.Join(root, ".github/workflows/deploy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Run  string            `yaml:"run"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(deployWorkflow, &doc); err != nil {
		t.Fatal(err)
	}

	var deployStepEnv map[string]string
	for _, job := range doc.Jobs {
		for _, step := range job.Steps {
			if step.Run == "make deploy" {
				deployStepEnv = step.Env
			}
		}
	}
	if deployStepEnv == nil {
		t.Fatal(`could not find the "run: make deploy" step in .github/workflows/deploy.yml — did it get renamed?`)
	}

	var missing []string
	for name := range required {
		if _, ok := deployStepEnv[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("ansible's .env template reads these vars via lookup('env', ...), but deploy.yml's \"make deploy\" step never sets them — they will silently deploy as empty regardless of GitHub configuration: %v", missing)
	}
}

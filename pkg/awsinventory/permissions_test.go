// checks that docs/cli/permissions/aws.md lists exactly the AWS calls export --aws can make, in its table and in its example policy

package awsinventory

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// check that the AWS actions docs/cli/permissions/aws.md documents are exactly the calls the EKS, IAM and EC2 interfaces allow, in the table and in the policy
func TestPermissionsDocMatchesCalls(t *testing.T) {
	var calls []string
	// the interfaces are the only way Collect reaches AWS, so their methods are every call it can make
	for prefix, iface := range map[string]reflect.Type{
		"eks": reflect.TypeFor[EKS](), "iam": reflect.TypeFor[IAM](), "ec2": reflect.TypeFor[EC2](),
	} {
		// naming each method as an IAM action, like eks:DescribeCluster
		for i := range iface.NumMethod() {
			calls = append(calls, prefix+":"+iface.Method(i).Name)
		}
	}
	slices.Sort(calls)
	// checking if Reads lists other actions than the calls, Reads is defined in awsinventory.go
	if !slices.Equal(Reads(), calls) {
		t.Errorf("Reads gives %v, the code calls %v", Reads(), calls)
	}

	b, err := os.ReadFile("../../docs/cli/permissions/aws.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	// the actions in the table, one per row starting with a backticked action
	var table []string
	for _, m := range regexp.MustCompile("(?m)^\\| `((?:eks|iam|ec2|sts|[a-z0-9]+):[A-Za-z]+)` \\|").FindAllStringSubmatch(doc, -1) {
		table = append(table, m[1])
	}
	slices.Sort(table)
	// checking if the table lists other actions than the calls
	if !slices.Equal(table, calls) {
		t.Errorf("docs/cli/permissions/aws.md's AWS table lists %v, the code calls %v", table, calls)
	}

	// the actions in the example policy, the first json block on the page
	m := regexp.MustCompile("(?s)```json\n(.*?)\n```").FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("docs/cli/permissions/aws.md has no example policy")
	}
	// the parts of the policy the test reads, each statement's actions and resources kept raw since each is one or a list
	var policy struct {
		Statement []struct {
			Action   json.RawMessage
			Resource json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(m[1]), &policy); err != nil {
		t.Fatalf("the example policy is not valid JSON: %v", err)
	}
	var inPolicy []string
	// collecting every statement's actions
	for _, st := range policy.Statement {
		var one string
		var many []string
		// checking if Action is one string, if not its read as a list
		if json.Unmarshal(st.Action, &one) == nil {
			many = []string{one}
		} else if err := json.Unmarshal(st.Action, &many); err != nil {
			t.Fatal(err)
		}
		inPolicy = append(inPolicy, many...)
		// checking if the statement allows every resource for an action other than ec2:Describe, since only those take no resource
		if strings.Contains(string(st.Resource), `"*"`) && slices.ContainsFunc(many, func(a string) bool { return !strings.HasPrefix(a, "ec2:Describe") }) {
			t.Errorf("only ec2:Describe actions may have Resource *, not %v", many)
		}
	}
	slices.Sort(inPolicy)
	// checking if the policy allows other actions than the calls
	if !slices.Equal(inPolicy, calls) {
		t.Errorf("the example policy allows %v, the code calls %v", inPolicy, calls)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

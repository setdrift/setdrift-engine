// compares setdrift's catalog claims, instance shapes, permission actions and CLI flags, with what each cloud's catalog answers
// the claims come from completeness_test.go, the one file allowed to read setdrift's tables, the answers from read-only catalog calls

package compare

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Claims are what setdrift says the catalogs hold, written by TestWriteCatalogClaims
type Claims struct {
	// Instances are each instance type's shape by cloud
	Instances []InstanceClaim `json:"instances"`
	// Actions are each permission row's actions by cloud
	Actions []ActionClaim `json:"actions"`
	// Flags are CLI flags setdrift's README tells a person to use, by command
	Flags []FlagClaim `json:"flags"`
}

// InstanceClaim is one instance type's shape as setdrift's table says
type InstanceClaim struct {
	Cloud    string  `json:"cloud"`
	Name     string  `json:"name"`
	VCPU     int     `json:"vcpu"`
	MemoryGi float64 `json:"memoryGi"`
	Arch     string  `json:"arch"`
}

// ActionClaim is one permission row's action on one cloud
type ActionClaim struct {
	Cloud  string `json:"cloud"`
	ID     string `json:"id"`
	Action string `json:"action"`
}

// FlagClaim is a flag of a cloud CLI command
type FlagClaim struct {
	// Command is the command whose help is read, like az aks create
	Command string `json:"command"`
	Flag    string `json:"flag"`
	// Covers is the inventory id the flag proves
	Covers string `json:"covers"`
}

// Answers are what the catalogs answered, by cloud and name, each value the CLI's JSON as it came
type Answers struct {
	// Instances are describe answers by cloud/name
	Instances map[string]json.RawMessage `json:"instances"`
	// Actions are the action names each cloud's catalog lists, by cloud
	Actions map[string][]string `json:"actions"`
	// Help is each command's help text
	Help map[string]string `json:"help"`
}

// CatalogCompare takes the claims and answers and gives back one result per claim, a claim the catalog didnt answer fails
func CatalogCompare(c Claims, a Answers) []Result {
	var out []Result
	for _, ic := range c.Instances {
		r := Result{Case: "catalog/instance-types", Run: ic.Cloud + "/" + ic.Name, Status: StatusPass, Source: map[string]string{"vcpu": strconv.Itoa(ic.VCPU), "memoryGi": fmt.Sprint(ic.MemoryGi), "arch": ic.Arch}}
		got, err := instanceShape(ic.Cloud, a.Instances[ic.Cloud+"/"+ic.Name])
		r.Target = got
		if err != nil {
			out = append(out, fail(r, Why("reading the instance shape", err)))
			continue
		}
		if d := shapeDiffer(ic, got); d != "" {
			r = fail(r, d)
		}
		out = append(out, r)
	}
	for _, ac := range c.Actions {
		r := Result{Case: "catalog/permissions", Run: ac.Cloud + "/" + ac.ID + "/" + ac.Action, Status: StatusPass}
		if !containsFold(a.Actions[ac.Cloud], ac.Action) {
			r = fail(r, fmt.Sprintf("%s's catalog has no action %s", ac.Cloud, ac.Action))
		}
		out = append(out, r)
	}
	for _, fc := range c.Flags {
		r := Result{Case: "catalog/cli-flags", Run: fc.Command + " " + fc.Flag, Status: StatusPass}
		if !strings.Contains(a.Help[fc.Command], fc.Flag) {
			r = fail(r, fmt.Sprintf("%s --help has no %s", fc.Command, fc.Flag))
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Case+out[i].Run < out[j].Case+out[j].Run })
	return out
}

// instanceShape takes a cloud and its describe answer and gives back vcpu, memoryGi and arch, as amd64 or arm64
func instanceShape(cloud string, raw json.RawMessage) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, Faultf("the %s catalog didnt answer", NameOf(cloud))
	}
	switch cloud {
	case "aws":
		var v struct {
			InstanceTypes []struct {
				VCpuInfo      struct{ DefaultVCpus int }
				MemoryInfo    struct{ SizeInMiB float64 }
				ProcessorInfo struct{ SupportedArchitectures []string }
			}
		}
		if err := json.Unmarshal(raw, &v); err != nil || len(v.InstanceTypes) != 1 {
			return nil, Faultf("aws answer isnt one instance type")
		}
		t := v.InstanceTypes[0]
		arch := "amd64"
		for _, a := range t.ProcessorInfo.SupportedArchitectures {
			if a == "arm64" {
				arch = "arm64"
			}
		}
		return map[string]string{"vcpu": strconv.Itoa(t.VCpuInfo.DefaultVCpus), "memoryGi": fmt.Sprint(t.MemoryInfo.SizeInMiB / 1024), "arch": arch}, nil
	case "azure":
		var v []struct {
			Capabilities []struct{ Name, Value string } `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &v); err != nil || len(v) == 0 {
			return nil, Faultf("azure answer isnt a VM size")
		}
		out := map[string]string{"arch": "amd64"}
		for _, c := range v[0].Capabilities {
			switch c.Name {
			case "vCPUs":
				out["vcpu"] = c.Value
			case "MemoryGB":
				out["memoryGi"] = c.Value
			case "CpuArchitectureType":
				if strings.EqualFold(c.Value, "Arm64") {
					out["arch"] = "arm64"
				}
			}
		}
		return out, nil
	case "gcp":
		var v struct {
			GuestCpus    int     `json:"guestCpus"`
			MemoryMb     float64 `json:"memoryMb"`
			Architecture string  `json:"architecture"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, Faultf("gcp answer isnt a machine type")
		}
		out := map[string]string{"vcpu": strconv.Itoa(v.GuestCpus), "memoryGi": fmt.Sprint(v.MemoryMb / 1024)}
		switch strings.ToUpper(v.Architecture) {
		case "ARM64":
			out["arch"] = "arm64"
		case "X86_64":
			out["arch"] = "amd64"
		}
		return out, nil
	}
	return nil, Faultf("cloud %s isnt aws, azure or gcp", NameOf(cloud))
}

// shapeDiffer takes a claim and the catalog's shape and says what differs, memory within 3 percent, arch only where the catalog says one
func shapeDiffer(c InstanceClaim, got map[string]string) string {
	var out []string
	if got["vcpu"] != strconv.Itoa(c.VCPU) {
		out = append(out, fmt.Sprintf("vcpu %s where setdrift says %d", got["vcpu"], c.VCPU))
	}
	m, err := strconv.ParseFloat(got["memoryGi"], 64)
	if err != nil || math.Abs(m-c.MemoryGi) > 0.03*c.MemoryGi {
		out = append(out, fmt.Sprintf("memory %s GiB where setdrift says %v", got["memoryGi"], c.MemoryGi))
	}
	if got["arch"] != "" && c.Arch != "" && got["arch"] != c.Arch {
		out = append(out, fmt.Sprintf("arch %s where setdrift says %s", got["arch"], c.Arch))
	}
	return strings.Join(out, ", ")
}

// containsFold says whether a list holds a name without regard to case, since AWS and Azure action names arent case sensitive
func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

// the limits a platform puts on a cluster's pod and Service ranges, from each cloud's docs, so a range kept from the source is checked before the cluster is made

package capability

import (
	"fmt"
	"net/netip"
)

// Network is the limits on a platform's pod and Service ranges
type Network struct {
	// PodsFromNodes means pods take addresses from the node network, like the AWS VPC CNI, so there's no pod range to set
	PodsFromNodes bool `json:"podsFromNodes,omitempty"`
	// Pods and Services are the limits on each range, nil when the platform sets none
	Pods     *RangeLimit `json:"pods,omitempty"`
	Services *RangeLimit `json:"services,omitempty"`
	// Flags are the create command's flags for each range, for the README's checklist, like --service-ipv4-cidr
	PodFlag     string `json:"podFlag,omitempty"`
	ServiceFlag string `json:"serviceFlag,omitempty"`
	// Defaults are the ranges a cluster gets when none is set, for people
	PodDefault     string `json:"podDefault,omitempty"`
	ServiceDefault string `json:"serviceDefault,omitempty"`
}

// RangeLimit is how large and small a range may be, by prefix length, and whether it must be private
type RangeLimit struct {
	// MinPrefix is the largest range, a /12 is 12, MaxPrefix the smallest, zero when there's no limit
	MinPrefix int `json:"minPrefix,omitempty"`
	MaxPrefix int `json:"maxPrefix,omitempty"`
	// Private means the range must be inside 10.0.0.0/8, 172.16.0.0/12 or 192.168.0.0/16
	Private bool `json:"private,omitempty"`
}

// privateRanges are the RFC 1918 ranges
var privateRanges = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16")}

// Check takes a range and gives back why the limit refuses it, nil when it fits
func (l *RangeLimit) Check(cidr string) error {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return fmt.Errorf("%q isn't a range like 10.0.0.0/16", cidr)
	}
	if l == nil {
		return nil
	}
	if l.MinPrefix > 0 && p.Bits() < l.MinPrefix {
		return fmt.Errorf("%s is larger than a /%d, the most it takes", cidr, l.MinPrefix)
	}
	if l.MaxPrefix > 0 && p.Bits() > l.MaxPrefix {
		return fmt.Errorf("%s is smaller than a /%d, the least it takes", cidr, l.MaxPrefix)
	}
	if l.Private && !Private(p) {
		return fmt.Errorf("%s isn't inside 10.0.0.0/8, 172.16.0.0/12 or 192.168.0.0/16", cidr)
	}
	return nil
}

// Private tells if a range is inside the RFC 1918 ranges
func Private(p netip.Prefix) bool {
	for _, r := range privateRanges {
		if r.Bits() <= p.Bits() && r.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

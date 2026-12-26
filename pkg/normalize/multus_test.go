// tests that the network status the thick Multus plugin writes on a Pod is removed, while the networks annotation the Pod asked with stays
// the managedFields are the ones Multus v4.3.2 left on kind, see test/e2e/inject-multus.sh

package normalize

import "testing"

// multusPod gives back a bare Pod asking for the storefront network, with the given sender's managedFields entry and the network status Multus wrote
func multusPod(sender string) string {
	return `{"apiVersion": "v1", "kind": "Pod",
	  "metadata": {"name": "web", "namespace": "shop",
	    "annotations": {"k8s.v1.cni.cncf.io/networks": "storefront",
	      "k8s.v1.cni.cncf.io/network-status": "[{\"name\":\"kindnet\",\"interface\":\"eth0\",\"ips\":[\"10.244.0.5\"],\"default\":true},{\"name\":\"shop/storefront\",\"interface\":\"net1\",\"ips\":[\"10.10.0.2\"]}]"},
	    "managedFields": [` + sender + `,
	      {"manager": "multus-daemon", "operation": "Update", "subresource": "status", "fieldsType": "FieldsV1",
	       "fieldsV1": {"f:metadata": {"f:annotations": {"f:k8s.v1.cni.cncf.io/network-status": {}}}}},
	      {"manager": "kubelet", "operation": "Update", "subresource": "status", "fieldsType": "FieldsV1", "fieldsV1": {"f:status": {"f:phase": {}}}}]},
	  "spec": {"containers": [{"name": "app", "image": "busybox:1.36"}]}}`
}

// check that the network status goes and the networks annotation stays, for a Pod made with kubectl create and one applied server side
func TestMultusNetworkStatusRemoved(t *testing.T) {
	for name, sender := range map[string]string{
		"create": `{"manager": "kubectl-create", "operation": "Update", "fieldsType": "FieldsV1",
		  "fieldsV1": {"f:metadata": {"f:annotations": {".": {}, "f:k8s.v1.cni.cncf.io/networks": {}}}, "f:spec": {"f:containers": {"k:{\"name\":\"app\"}": {".": {}, "f:image": {}, "f:name": {}}}}}}`,
		"apply": `{"manager": "kubectl", "operation": "Apply", "fieldsType": "FieldsV1",
		  "fieldsV1": {"f:metadata": {"f:annotations": {"f:k8s.v1.cni.cncf.io/networks": {}}}, "f:spec": {"f:containers": {"k:{\"name\":\"app\"}": {".": {}, "f:image": {}, "f:name": {}}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			got := run(t, parse(t, multusPod(sender)))
			// checking that only the networks annotation is left
			if a := jsonOf(got["metadata"].(map[string]any)["annotations"]); a != `{"k8s.v1.cni.cncf.io/networks":"storefront"}` {
				t.Errorf("annotations %s, want only the networks annotation", a)
			}
		})
	}
}

// check that a network status the sender still owns stays as sent, Multus takes it over when it writes a different value, as inject-multus.sh shows for a copied Pod
func TestMultusNetworkStatusSentKept(t *testing.T) {
	sender := `{"manager": "kubectl", "operation": "Apply", "fieldsType": "FieldsV1",
	  "fieldsV1": {"f:metadata": {"f:annotations": {"f:k8s.v1.cni.cncf.io/networks": {}, "f:k8s.v1.cni.cncf.io/network-status": {}}}, "f:spec": {"f:containers": {"k:{\"name\":\"app\"}": {".": {}, "f:image": {}, "f:name": {}}}}}}`
	got := run(t, parse(t, multusPod(sender)))
	// checking that both annotations are left
	if a := got["metadata"].(map[string]any)["annotations"].(map[string]any); len(a) != 2 {
		t.Errorf("annotations %s, want both kept", jsonOf(a))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

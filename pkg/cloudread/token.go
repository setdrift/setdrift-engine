// reads the issuer of the pod's own ServiceAccount token, decoded here and never sent, logged or kept, to prove the cloud's cluster is the one the agent runs in

package cloudread

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
)

// DefaultTokenFile is where Kubernetes mounts the pod's ServiceAccount token
const DefaultTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// tokenFile takes the environment and the pod's own token file, and gives back the token the cloud identity is built on, the one its webhook projected, else the pod's own
func tokenFile(env Env, own string) string {
	// going through the files each workload identity projects, in turn
	for _, v := range []string{"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", "AWS_WEB_IDENTITY_TOKEN_FILE", "AZURE_FEDERATED_TOKEN_FILE"} {
		if f := env(v); f != "" {
			return f
		}
	}
	if own != "" {
		return own
	}
	return DefaultTokenFile
}

// Issuer takes a token file and gives back the iss claim of the JWT in it, empty when it cant be read or has none
// only the payload's iss is decoded, the token itself never leaves this function
func Issuer(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(string(b)), ".")
	// checking if its a JWT, three parts
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	// the one claim read
	var claims struct {
		Iss string `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Iss
}

// sameIssuer tells if two issuer URLs name the same issuer, a trailing slash aside, since clouds keep it as given
func sameIssuer(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

// eksRegion takes an EKS issuer, https://oidc.eks.<region>.amazonaws.com/id/<id>, and gives back its region, empty for any other issuer
func eksRegion(iss string) string {
	rest, ok := strings.CutPrefix(iss, "https://oidc.eks.")
	if !ok {
		return ""
	}
	region, _, ok := strings.Cut(rest, ".amazonaws.com")
	if !ok {
		return ""
	}
	return region
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

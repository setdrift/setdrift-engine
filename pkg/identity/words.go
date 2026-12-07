// the identity report in plain words, for RESTORE.md, like "shop/orders uses role orders-prod to reach S3 with s3:GetObject on acme-orders"

package identity

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// services names a cloud's service by the prefix of its actions, a prefix not here is shown as it is
var services = map[string]map[string]string{
	AWS: {"s3": "S3", "secretsmanager": "Secrets Manager", "ssm": "Systems Manager", "sqs": "SQS", "sns": "SNS", "dynamodb": "DynamoDB",
		"kms": "KMS", "ecr": "ECR", "logs": "CloudWatch Logs", "cloudwatch": "CloudWatch", "rds": "RDS", "sts": "STS", "lambda": "Lambda"},
	Azure: {"Microsoft.Storage": "Azure Storage", "Microsoft.KeyVault": "Key Vault", "Microsoft.ServiceBus": "Service Bus",
		"Microsoft.EventHub": "Event Hubs", "Microsoft.DocumentDB": "Cosmos DB", "Microsoft.Sql": "Azure SQL", "Microsoft.ContainerRegistry": "Container Registry"},
	GCP: {"storage": "Cloud Storage", "secretmanager": "Secret Manager", "pubsub": "Pub/Sub", "cloudkms": "Cloud KMS", "logging": "Cloud Logging",
		"monitoring": "Cloud Monitoring", "cloudsql": "Cloud SQL", "datastore": "Datastore", "bigquery": "BigQuery", "artifactregistry": "Artifact Registry"},
}

// Lines gives back what the report's identity may do, a line per statement and service, for RESTORE.md
func Lines(r Report) []string {
	var out []string
	who := describe(r)
	for _, st := range r.Statements {
		on := resources(r.Cloud, st.Resources)
		when := ""
		// checking if the statement has a condition, if so the line says it applies only then
		if st.Condition != "" {
			when = ", only when " + condition(st.Condition)
		}
		// checking if its a grant of everything but some actions
		if len(st.Actions) == 0 && len(st.NotActions) > 0 {
			out = append(out, fmt.Sprintf("%s may do everything except %s on %s (%s)%s", who, strings.Join(st.NotActions, ", "), on, st.From, when))
			continue
		}
		verb := "to reach"
		// checking if its a denial
		if st.Effect == "Deny" {
			verb = "is denied"
		}
		// invoking byService to group the actions by the service theyre of, its defined below
		for _, g := range byService(r.Cloud, st.Actions) {
			line := fmt.Sprintf("%s %s %s with %s on %s (%s)%s", who, verb, g.service, strings.Join(g.actions, ", "), on, st.From, when)
			// checking if the statement takes some actions back, like an Azure role's not-actions
			if len(st.NotActions) > 0 {
				line += ", except " + strings.Join(st.NotActions, ", ")
			}
			out = append(out, line)
		}
	}
	return out
}

// describe names the ServiceAccount and the identity it uses, "shop/orders uses role orders-prod"
func describe(r Report) string {
	sa := "`" + r.ServiceAccount + "`"
	// checking if its every ServiceAccount of a namespace
	if ns, ok := strings.CutSuffix(r.ServiceAccount, "/*"); ok {
		sa = "every ServiceAccount in `" + ns + "`"
	}
	switch {
	case r.Identity == "direct":
		return sa + ", granted directly,"
	case r.Cloud == AWS:
		return sa + " uses role `" + r.Identity[strings.LastIndex(r.Identity, "/")+1:] + "`"
	case r.Cloud == Azure:
		return sa + " uses managed identity `" + r.Identity + "`"
	}
	return sa + " acts as `" + r.Identity + "`"
}

// group is a service and the actions of it a statement names
type group struct {
	service string
	actions []string
}

// byService groups actions by the service theyre of, in order of the service's name
func byService(cloud string, actions []string) []group {
	by := map[string][]string{}
	for _, a := range actions {
		// invoking service for the name of the service, its defined below
		s := service(cloud, a)
		by[s] = append(by[s], a)
	}
	var out []group
	for s, as := range by {
		out = append(out, group{s, as})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].service < out[j].service })
	return out
}

// service gives back the name of the service an action is of, like S3 for s3:GetObject
func service(cloud, action string) string {
	var prefix string
	switch cloud {
	case AWS:
		prefix, _, _ = strings.Cut(action, ":")
	case Azure:
		prefix, _, _ = strings.Cut(action, "/")
	default:
		prefix, _, _ = strings.Cut(action, ".")
	}
	// checking if its every service
	if prefix == "*" {
		return "every service"
	}
	if name, ok := services[cloud][prefix]; ok {
		return name
	}
	return prefix
}

// resources gives back the resources a statement names, short, the bucket or vault and not its whole ARN or id
func resources(cloud string, rs []string) string {
	var out []string
	for _, r := range rs {
		// invoking short for the readable part, its defined below
		out = append(out, "`"+short(cloud, r)+"`")
	}
	// checking if it names none or every resource
	if len(out) == 0 || len(rs) == 1 && rs[0] == "*" {
		return "every resource"
	}
	return strings.Join(out, ", ")
}

// short gives back the readable part of a resource, an ARN's resource, an Azure id's last name, or a Google project
func short(cloud, r string) string {
	switch cloud {
	case AWS:
		// arn:aws:s3:::acme-orders/* is acme-orders/*, arn:aws:secretsmanager:us-east-2:111122223333:secret:prod/db-AbCdEf is secret:prod/db-AbCdEf
		if parts := strings.SplitN(r, ":", 6); len(parts) == 6 {
			return parts[5]
		}
	case Azure:
		// /subscriptions/.../storageAccounts/acmeorders is storageAccounts/acmeorders, a resource group or subscription by its kind
		parts := strings.Split(strings.Trim(r, "/"), "/")
		if len(parts) >= 2 {
			return parts[len(parts)-2] + "/" + parts[len(parts)-1]
		}
	}
	return r
}

// condition gives back a statement's condition for a line, a Google condition's title as it is and an AWS one's JSON
func condition(c string) string {
	// checking if its JSON, if so it goes in a code span
	if json.Valid([]byte(c)) {
		return "`" + c + "`"
	}
	return c
}

// annotation gives back the annotation key of a snapshot's manifest, empty when it has none
func annotation(manifest, key string) string {
	var m struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	// the error is ignored since its a snapshot's manifest, JSON the export wrote
	_ = json.Unmarshal([]byte(manifest), &m)
	return m.Metadata.Annotations[key]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

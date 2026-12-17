// sends snapshots to an S3 bucket, or an S3-compatible store, with the credentials the pod gets from its cloud (IRSA, Pod Identity) or the environment

package agent

import (
	"bytes"
	"context"
	"errors"
	"path"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// S3Destination writes <prefix>/<id>.pb.zst and its .sig to a bucket, like DirDestination
type S3Destination struct {
	// the bucket and the key prefix, which can be empty
	Bucket, Prefix string
	// the S3 client
	Client *s3.Client
}

// S3Options are the settings for NewS3, from the agent's flags
type S3Options struct {
	Bucket, Prefix, Region string
	// an S3-compatible endpoint like MinIO, empty for AWS
	Endpoint string
	// path-style addressing, which most S3-compatible stores need
	PathStyle bool
}

// NewS3 takes the options and builds the destination, credentials come from the default AWS chain
func NewS3(ctx context.Context, o S3Options) (*S3Destination, error) {
	if o.Bucket == "" {
		return nil, errors.New("--s3-bucket is required with --destination s3")
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(o.Region))
	if err != nil {
		return nil, err
	}
	// checking if a region was found anywhere, without one every send would fail
	if cfg.Region == "" {
		return nil, errors.New("--s3-region is required when the environment sets no AWS region")
	}
	client := s3.NewFromConfig(cfg, func(opts *s3.Options) {
		if o.Endpoint != "" {
			opts.BaseEndpoint = aws.String(o.Endpoint)
			// sending a plain body with no trailing checksum, since many S3-compatible stores reject the aws-chunked form the SDK uses by default
			opts.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		}
		opts.UsePathStyle = o.PathStyle
	})
	return &S3Destination{Bucket: o.Bucket, Prefix: o.Prefix, Client: client}, nil
}

// Name says which bucket
func (d *S3Destination) Name() string { return "s3 " + d.Bucket }

// Send uploads the signature, then the snapshot, so a snapshot is never in the bucket without its signature
// an access error is retried like any other, a fixed IAM policy then lets the buffer drain
func (d *S3Destination) Send(ctx context.Context, e Entry) (Outcome, error) {
	sig, err := snapshot.MarshalSig(e.Signature)
	if err != nil {
		return Drop, err
	}
	key := path.Join(d.Prefix, e.ID+".pb.zst")
	for _, obj := range []struct {
		key, contentType string
		body             []byte
	}{
		{key + ".sig", "application/json", sig},
		{key, "application/zstd", e.Body},
	} {
		_, err := d.Client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      aws.String(d.Bucket),
			Key:         aws.String(obj.key),
			Body:        bytes.NewReader(obj.body),
			ContentType: aws.String(obj.contentType),
		})
		if err != nil {
			var api smithy.APIError
			// checking if its the store saying the object is too large, that never succeeds on retry
			if errors.As(err, &api) && api.ErrorCode() == "EntityTooLarge" {
				return Drop, err
			}
			return Retry, err
		}
	}
	return Delivered, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

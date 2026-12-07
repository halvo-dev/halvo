package http

import (
	"math"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/shared/secret"
)

// ParseTarget applies the explicit PATCH fields to a previously loaded target.
// Unknown fields, explicit nulls and wrong types fail before persistence.
func ParseTarget(obj jsonbody.Object, old *backups.Target) (backups.TargetInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "name", "kind", "root", "s3", "gateway_url", "gateway_ca_pem", "allow_private_network", "is_default", "max_bytes", "min_free_bytes")
	var in backups.TargetInput
	if old != nil {
		v := old.View
		in = backups.TargetInput{Name: v.Name, Kind: v.Kind, Root: v.Root, S3: v.S3, GatewayURL: v.GatewayUrl, CAPEM: &old.CA, AllowPrivateNetwork: v.AllowPrivateNetwork, IsDefault: v.IsDefault, MaxBytes: v.MaxBytes, MinFreeBytes: v.MinFreeBytes}
		in.ExpectedConfigVersion = old.ConfigVersion
	}
	for _, v := range []struct {
		name string
		dst  *string
	}{{"name", &in.Name}, {"kind", (*string)(&in.Kind)}} {
		if s, ok := f.String("", obj, v.name, old == nil); ok {
			*v.dst = s
		}
	}
	for _, v := range []struct {
		name string
		dst  **string
	}{{"root", &in.Root}, {"gateway_url", &in.GatewayURL}, {"gateway_ca_pem", &in.CAPEM}} {
		if value, present := obj[v.name]; present && value == nil {
			*v.dst = nil
			continue
		}
		if s, ok := f.String("", obj, v.name, false); ok {
			*v.dst = &s
		}
	}
	for _, v := range []struct {
		name string
		dst  *bool
	}{{"allow_private_network", &in.AllowPrivateNetwork}, {"is_default", &in.IsDefault}} {
		if x, exists := obj[v.name]; exists {
			b, ok := x.(bool)
			if !ok {
				f.Add("/"+v.name, apierrors.ValidationFailed)
			} else {
				*v.dst = b
			}
		}
	}
	for _, v := range []struct {
		name string
		dst  **int64
		min  int64
	}{{"max_bytes", &in.MaxBytes, 1 << 30}, {"min_free_bytes", &in.MinFreeBytes, 0}} {
		if value, exists := obj[v.name]; exists {
			if value == nil {
				*v.dst = nil
				continue
			}
			if n, ok := f.Int("", obj, v.name, v.min, math.MaxInt64); ok {
				*v.dst = &n
			}
		}
	}
	if value, exists := obj["s3"]; exists && value == nil {
		in.S3 = nil
	} else if exists {
		if o, ok := f.Object("", obj, "s3"); ok {
			f.Only("/s3", o, "endpoint", "region", "bucket", "prefix", "path_style", "access_key_id", "secret_access_key")
			s3 := &openapi.BackupTargetS3{}
			for _, v := range []struct {
				name string
				dst  *string
			}{{"endpoint", &s3.Endpoint}, {"region", &s3.Region}, {"bucket", &s3.Bucket}, {"prefix", &s3.Prefix}, {"access_key_id", &s3.AccessKeyId}} {
				*v.dst, _ = f.String("/s3", o, v.name, true)
			}
			b, ok := o["path_style"].(bool)
			if !ok {
				f.Add("/s3/path_style", apierrors.ValidationFailed)
			}
			s3.PathStyle = b
			if s, ok := f.String("/s3", o, "secret_access_key", false); ok {
				if len(s) < 1 || len(s) > 1024 {
					f.Add("/s3/secret_access_key", apierrors.ValidationFailed)
				} else {
					in.Secret = secret.New(s)
				}
			}
			in.S3 = s3
		}
	}
	if err := f.Err(); err != nil {
		return in, err
	}
	return in, backups.ValidateTarget(in)
}

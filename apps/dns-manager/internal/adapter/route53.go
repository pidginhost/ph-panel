package adapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
)

// Route53Config holds AWS credentials for Route53.
type Route53Config struct {
	AccessKeyID     string
	SecretAccessKey string
	Region          string
}

// Route53Adapter implements DNSAdapter for AWS Route53.
type Route53Adapter struct {
	client *route53.Client
}

func NewRoute53Adapter(cfg Route53Config) (*Route53Adapter, error) {
	if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, fmt.Errorf("route53: access_key_id and secret_access_key required")
	}
	region := cfg.Region
	if region == "" {
		region = "us-east-1"
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("route53: load aws config: %w", err)
	}

	return &Route53Adapter{client: route53.NewFromConfig(awsCfg)}, nil
}

func (a *Route53Adapter) ProviderName() string { return "route53" }
func (a *Route53Adapter) Close() error         { return nil }

func (a *Route53Adapter) Ping(ctx context.Context) error {
	_, err := a.client.ListHostedZones(ctx, &route53.ListHostedZonesInput{MaxItems: aws.Int32(1)})
	return err
}

func (a *Route53Adapter) ListZones(ctx context.Context) ([]Zone, error) {
	var zones []Zone
	var marker *string

	for {
		out, err := a.client.ListHostedZones(ctx, &route53.ListHostedZonesInput{
			Marker: marker,
		})
		if err != nil {
			return nil, fmt.Errorf("route53: list zones: %w", err)
		}

		for _, hz := range out.HostedZones {
			id := strings.TrimPrefix(aws.ToString(hz.Id), "/hostedzone/")
			status := "active"
			if hz.Config != nil && hz.Config.PrivateZone {
				status = "private"
			}
			zones = append(zones, Zone{
				ID:          id,
				Name:        strings.TrimSuffix(aws.ToString(hz.Name), "."),
				Status:      status,
				RecordCount: int(aws.ToInt64(hz.ResourceRecordSetCount)),
			})
		}

		if !out.IsTruncated {
			break
		}
		marker = out.NextMarker
	}

	return zones, nil
}

func (a *Route53Adapter) GetZone(ctx context.Context, zoneID string) (*Zone, error) {
	out, err := a.client.GetHostedZone(ctx, &route53.GetHostedZoneInput{
		Id: aws.String(zoneID),
	})
	if err != nil {
		return nil, fmt.Errorf("route53: get zone %s: %w", zoneID, err)
	}

	hz := out.HostedZone
	var ns []string
	if out.DelegationSet != nil {
		ns = out.DelegationSet.NameServers
	}

	status := "active"
	if hz.Config != nil && hz.Config.PrivateZone {
		status = "private"
	}

	return &Zone{
		ID:          strings.TrimPrefix(aws.ToString(hz.Id), "/hostedzone/"),
		Name:        strings.TrimSuffix(aws.ToString(hz.Name), "."),
		Status:      status,
		Nameservers: ns,
		RecordCount: int(aws.ToInt64(hz.ResourceRecordSetCount)),
	}, nil
}

func (a *Route53Adapter) ListRecords(ctx context.Context, zoneID string) ([]Record, error) {
	var records []Record

	input := &route53.ListResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
	}

	for {
		out, err := a.client.ListResourceRecordSets(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("route53: list records for zone %s: %w", zoneID, err)
		}

		for _, rrs := range out.ResourceRecordSets {
			recType := string(rrs.Type)
			name := strings.TrimSuffix(aws.ToString(rrs.Name), ".")
			ttl := int(aws.ToInt64(rrs.TTL))

			if rrs.AliasTarget != nil {
				id := r53RecordID(name, recType, aws.ToString(rrs.AliasTarget.DNSName))
				records = append(records, Record{
					ID:      id,
					Type:    recType,
					Name:    name,
					Content: "ALIAS " + strings.TrimSuffix(aws.ToString(rrs.AliasTarget.DNSName), "."),
					TTL:     ttl,
				})
				continue
			}

			for _, rr := range rrs.ResourceRecords {
				content := strings.TrimSuffix(aws.ToString(rr.Value), ".")
				priority := 0
				if recType == "MX" || recType == "SRV" {
					priority, content = parsePriorityFromContent(recType, aws.ToString(rr.Value))
					content = strings.TrimSuffix(content, ".")
				}

				id := r53RecordID(name, recType, aws.ToString(rr.Value))
				records = append(records, Record{
					ID:       id,
					Type:     recType,
					Name:     name,
					Content:  content,
					TTL:      ttl,
					Priority: priority,
				})
			}
		}

		if !out.IsTruncated {
			break
		}
		input.StartRecordName = out.NextRecordName
		input.StartRecordType = out.NextRecordType
	}

	return records, nil
}

func (a *Route53Adapter) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	value := r53Value(input)
	change := r53types.Change{
		Action: r53types.ChangeActionCreate,
		ResourceRecordSet: &r53types.ResourceRecordSet{
			Name:            aws.String(input.Name),
			Type:            r53types.RRType(input.Type),
			TTL:             aws.Int64(int64(input.TTL)),
			ResourceRecords: []r53types.ResourceRecord{{Value: aws.String(value)}},
		},
	}

	_, err := a.client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
		ChangeBatch:  &r53types.ChangeBatch{Changes: []r53types.Change{change}},
	})
	if err != nil {
		return nil, fmt.Errorf("route53: create record: %w", err)
	}

	return &Record{
		ID:       r53RecordID(input.Name, input.Type, value),
		Type:     input.Type,
		Name:     input.Name,
		Content:  input.Content,
		TTL:      input.TTL,
		Priority: input.Priority,
		Comment:  input.Comment,
	}, nil
}

func (a *Route53Adapter) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	value := r53Value(input)
	change := r53types.Change{
		Action: r53types.ChangeActionUpsert,
		ResourceRecordSet: &r53types.ResourceRecordSet{
			Name:            aws.String(input.Name),
			Type:            r53types.RRType(input.Type),
			TTL:             aws.Int64(int64(input.TTL)),
			ResourceRecords: []r53types.ResourceRecord{{Value: aws.String(value)}},
		},
	}

	_, err := a.client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
		ChangeBatch:  &r53types.ChangeBatch{Changes: []r53types.Change{change}},
	})
	if err != nil {
		return nil, fmt.Errorf("route53: update record: %w", err)
	}

	return &Record{
		ID:       r53RecordID(input.Name, input.Type, value),
		Type:     input.Type,
		Name:     input.Name,
		Content:  input.Content,
		TTL:      input.TTL,
		Priority: input.Priority,
		Comment:  input.Comment,
	}, nil
}

func (a *Route53Adapter) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	// We need the full record details to delete in Route53.
	// List records and find the matching one.
	records, err := a.ListRecords(ctx, zoneID)
	if err != nil {
		return fmt.Errorf("route53: delete record: %w", err)
	}

	var target *Record
	for _, r := range records {
		if r.ID == recordID {
			target = &r
			break
		}
	}
	if target == nil {
		return fmt.Errorf("route53: record %s not found", recordID)
	}

	value := r53Value(RecordInput{
		Type: target.Type, Name: target.Name,
		Content: target.Content, Priority: target.Priority,
	})

	change := r53types.Change{
		Action: r53types.ChangeActionDelete,
		ResourceRecordSet: &r53types.ResourceRecordSet{
			Name:            aws.String(target.Name),
			Type:            r53types.RRType(target.Type),
			TTL:             aws.Int64(int64(target.TTL)),
			ResourceRecords: []r53types.ResourceRecord{{Value: aws.String(value)}},
		},
	}

	_, err = a.client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
		ChangeBatch:  &r53types.ChangeBatch{Changes: []r53types.Change{change}},
	})
	if err != nil {
		return fmt.Errorf("route53: delete record: %w", err)
	}
	return nil
}

func (a *Route53Adapter) ExportZone(ctx context.Context, zoneID string) (string, error) {
	zone, err := a.GetZone(ctx, zoneID)
	if err != nil {
		return "", err
	}
	records, err := a.ListRecords(ctx, zoneID)
	if err != nil {
		return "", err
	}
	return ExportRecordsToBIND(zone.Name, records), nil
}

func (a *Route53Adapter) ImportZone(ctx context.Context, zoneID string, bindData string) ([]Record, error) {
	inputs, err := ParseBINDRecords(bindData)
	if err != nil {
		return nil, fmt.Errorf("route53: parse bind data: %w", err)
	}

	var created []Record
	for _, inp := range inputs {
		rec, err := a.CreateRecord(ctx, zoneID, inp)
		if err != nil {
			continue
		}
		created = append(created, *rec)
	}
	return created, nil
}

// r53RecordID generates a deterministic ID from name+type+value since Route53 has no record IDs.
func r53RecordID(name, recType, value string) string {
	h := sha256.Sum256([]byte(name + "|" + recType + "|" + value))
	return hex.EncodeToString(h[:8])
}

// r53Value builds the Route53 value string (e.g. "10 mail.example.com." for MX).
func r53Value(input RecordInput) string {
	switch input.Type {
	case "MX":
		return strconv.Itoa(input.Priority) + " " + input.Content + "."
	case "SRV":
		return strconv.Itoa(input.Priority) + " " + input.Content
	case "CNAME", "NS":
		return strings.TrimSuffix(input.Content, ".") + "."
	case "TXT":
		content := input.Content
		if !strings.HasPrefix(content, "\"") {
			content = "\"" + content + "\""
		}
		return content
	default:
		return input.Content
	}
}

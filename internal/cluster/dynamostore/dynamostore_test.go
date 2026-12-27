package dynamostore

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/FlorinAsavoaie/tailrace/internal/awstest"
	"github.com/FlorinAsavoaie/tailrace/internal/cluster"
)

// Routers of the previous version must understand what we store.
func TestAttributeNames(t *testing.T) {
	for _, tt := range []struct {
		record any
		want   []string
	}{
		{memberRecord{}, []string{"addr", "az", "beat", "healthy", "interval", "leaving", "ready", "serving", "unfit", "unreachable"}},
		{leaseRecord{}, []string{"expires", "leader", "secondary", "term"}},
	} {
		item, err := attributevalue.MarshalMap(tt.record)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(item)); !slices.Equal(got, tt.want) {
			t.Errorf("%T has attributes %v, want %v", tt.record, got, tt.want)
		}
	}
}

// DynamoDB ignores a time to live that isn't a number of seconds.
func TestLeaseExpiry(t *testing.T) {
	want := leaseRecord{Leader: "i-1", Term: 1, Expires: time.Unix(2e9, 0)}
	item, err := attributevalue.MarshalMap(want)
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := item["expires"].(*types.AttributeValueMemberN); !ok || n.Value != "2000000000" {
		t.Errorf("expires = %#v, want the number 2000000000", item["expires"])
	}
	var got leaseRecord
	if err := attributevalue.UnmarshalMap(item, &got); err != nil || got != want {
		t.Errorf("read %+v, %v, want %+v", got, err, want)
	}
	// Previous versions store none.
	delete(item, "expires")
	got = leaseRecord{}
	if err := attributevalue.UnmarshalMap(item, &got); err != nil || !got.Expires.IsZero() {
		t.Errorf("read %+v, %v, want no expiry", got, err)
	}
}

func TestStore(t *testing.T) {
	client := dynamodb.NewFromConfig(awstest.Config(t))
	ctx := t.Context()
	awstest.Must(client.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName: aws.String("routers"), BillingMode: types.BillingModePayPerRequest,
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String("cluster"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String("id"), KeyType: types.KeyTypeRange},
		},
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String("cluster"), AttributeType: types.ScalarAttributeTypeS},
			{AttributeName: aws.String("id"), AttributeType: types.ScalarAttributeTypeS},
		},
	}))(t)
	s := New(client, "routers", "x")
	other := New(client, "routers", "y")

	m := cluster.Member{ID: "i-1", Zone: "a", Addr: "100.64.0.1", Beat: 1e18 + 1, Healthy: true, Serving: []string{"rtb-1"}}
	for _, err := range []error{s.Heartbeat(ctx, m), other.Heartbeat(ctx, cluster.Member{ID: "i-2"})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	expires := time.Unix(2e9, 0)
	first := cluster.Lease{Table: "rtb-1", Leader: "i-1", Term: 1, Expires: expires}
	for _, step := range []struct {
		lease cluster.Lease
		want  bool
	}{
		{first, true},
		{cluster.Lease{Table: "rtb-1", Leader: "i-2", Term: 1}, false},
		{cluster.Lease{Table: "rtb-1", Leader: "i-2", Term: 3}, false},
		{cluster.Lease{Table: "rtb-1", Leader: "i-1", Secondary: "i-2", Term: 2, Expires: expires}, true},
		{cluster.Lease{Table: "rtb-1", Leader: "i-3", Term: 2}, false},
	} {
		if got := awstest.Must(s.SetLease(ctx, step.lease))(t); got != step.want {
			t.Errorf("SetLease(%+v) = %v, want %v", step.lease, got, step.want)
		}
	}
	members, leases, err := s.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(members, []cluster.Member{m}) {
		t.Errorf("members = %+v, want %+v", members, m)
	}
	if want := (cluster.Lease{Table: "rtb-1", Leader: "i-1", Secondary: "i-2", Term: 2, Expires: expires}); len(leases) != 1 || leases["rtb-1"] != want {
		t.Errorf("leases = %+v, want %+v", leases, want)
	}
	if err := s.Leave(ctx, "i-1"); err != nil {
		t.Fatal(err)
	}
	if members, _, _ := s.Load(ctx); len(members) != 0 {
		t.Errorf("members after leaving = %+v", members)
	}
}

func TestCapacity(t *testing.T) {
	client := dynamodb.NewFromConfig(awstest.Config(t))
	ctx := t.Context()
	awstest.Must(client.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName: aws.String("capacity"), BillingMode: types.BillingModeProvisioned,
		ProvisionedThroughput: &types.ProvisionedThroughput{ReadCapacityUnits: aws.Int64(5), WriteCapacityUnits: aws.Int64(2)},
		KeySchema:             []types.KeySchemaElement{{AttributeName: aws.String("id"), KeyType: types.KeyTypeHash}},
		AttributeDefinitions:  []types.AttributeDefinition{{AttributeName: aws.String("id"), AttributeType: types.ScalarAttributeTypeS}},
	}))(t)
	s := New(client, "capacity", "x")
	if got := awstest.Must(s.Capacity(ctx))(t); got != 2 {
		t.Errorf("capacity = %v, want the smaller of reads and writes, 2", got)
	}
	s.loadUnits = 5
	if got := awstest.Must(s.Capacity(ctx))(t); got != 1 {
		t.Errorf("capacity = %v with Loads of 5 units, want 1", got)
	}
	awstest.Must(client.UpdateTable(ctx, &dynamodb.UpdateTableInput{TableName: aws.String("capacity"), BillingMode: types.BillingModePayPerRequest}))(t)
	if got := awstest.Must(s.Capacity(ctx))(t); got != 0 {
		t.Errorf("capacity on demand = %v, want 0", got)
	}
}

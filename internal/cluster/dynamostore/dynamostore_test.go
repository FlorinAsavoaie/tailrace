package dynamostore

import (
	"maps"
	"reflect"
	"slices"
	"testing"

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
		{memberRecord{}, []string{"addr", "az", "beat", "healthy", "ready", "serving"}},
		{leaseRecord{}, []string{"leader", "secondary", "term"}},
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
	first := cluster.Lease{Table: "rtb-1", Leader: "i-1", Term: 1}
	for _, step := range []struct {
		lease cluster.Lease
		want  bool
	}{
		{first, true},
		{cluster.Lease{Table: "rtb-1", Leader: "i-2", Term: 1}, false},
		{cluster.Lease{Table: "rtb-1", Leader: "i-2", Term: 3}, false},
		{cluster.Lease{Table: "rtb-1", Leader: "i-1", Secondary: "i-2", Term: 2}, true},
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
	if want := (cluster.Lease{Table: "rtb-1", Leader: "i-1", Secondary: "i-2", Term: 2}); len(leases) != 1 || leases["rtb-1"] != want {
		t.Errorf("leases = %+v, want %+v", leases, want)
	}
}

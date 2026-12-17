package sdkserver

import (
	"context"
	"slices"

	"agones.dev/agones/pkg/sdk"
	sdkbeta "agones.dev/agones/pkg/sdk/beta"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// beta is the beta SDK service, which Agones keeps for the SDKs that still
// call it. It turns each call into the stable one and back, so the rules
// are written once, in counts.go.
// Upstream: pkg/sdkserver/beta.go.
type beta struct {
	sdkbeta.UnimplementedSDKServer
	stable sdk.SDKServer
}

func (b beta) GetCounter(ctx context.Context, in *sdkbeta.GetCounterRequest) (*sdkbeta.Counter, error) {
	counter, err := b.stable.GetCounter(ctx, &sdk.GetCounterRequest{Name: in.GetName()})
	return betaCounter(counter), err
}

func (b beta) UpdateCounter(ctx context.Context, in *sdkbeta.UpdateCounterRequest) (*sdkbeta.Counter, error) {
	request := &sdk.UpdateCounterRequest{}
	if update := in.GetCounterUpdateRequest(); update != nil {
		request.CounterUpdateRequest = &sdk.CounterUpdateRequest{
			Name:      update.GetName(),
			Count:     copyNumber(update.GetCount()),
			Capacity:  copyNumber(update.GetCapacity()),
			CountDiff: update.GetCountDiff(),
		}
	}
	counter, err := b.stable.UpdateCounter(ctx, request)
	return betaCounter(counter), err
}

func (b beta) GetList(ctx context.Context, in *sdkbeta.GetListRequest) (*sdkbeta.List, error) {
	list, err := b.stable.GetList(ctx, &sdk.GetListRequest{Name: in.GetName()})
	return betaList(list), err
}

func (b beta) UpdateList(ctx context.Context, in *sdkbeta.UpdateListRequest) (*sdkbeta.List, error) {
	request := &sdk.UpdateListRequest{}
	if list := in.GetList(); list != nil {
		request.List = &sdk.List{Name: list.GetName(), Capacity: list.GetCapacity(), Values: slices.Clone(list.GetValues())}
	}
	if mask := in.GetUpdateMask(); mask != nil {
		request.UpdateMask = &fieldmaskpb.FieldMask{Paths: slices.Clone(mask.GetPaths())}
	}
	list, err := b.stable.UpdateList(ctx, request)
	return betaList(list), err
}

func (b beta) AddListValue(ctx context.Context, in *sdkbeta.AddListValueRequest) (*sdkbeta.List, error) {
	list, err := b.stable.AddListValue(ctx, &sdk.AddListValueRequest{Name: in.GetName(), Value: in.GetValue()})
	return betaList(list), err
}

func (b beta) RemoveListValue(ctx context.Context, in *sdkbeta.RemoveListValueRequest) (*sdkbeta.List, error) {
	list, err := b.stable.RemoveListValue(ctx, &sdk.RemoveListValueRequest{Name: in.GetName(), Value: in.GetValue()})
	return betaList(list), err
}

// betaCounter is a stable Counter as the beta service hands it out.
func betaCounter(counter *sdk.Counter) *sdkbeta.Counter {
	if counter == nil {
		return nil
	}
	return &sdkbeta.Counter{Name: counter.GetName(), Count: counter.GetCount(), Capacity: counter.GetCapacity()}
}

// betaList is a stable List as the beta service hands it out.
func betaList(list *sdk.List) *sdkbeta.List {
	if list == nil {
		return nil
	}
	return &sdkbeta.List{Name: list.GetName(), Capacity: list.GetCapacity(), Values: slices.Clone(list.GetValues())}
}

// copyNumber copies a wrapped number and keeps a missing one missing: in a
// CounterUpdateRequest, a missing count or capacity is one left alone.
func copyNumber(number *wrapperspb.Int64Value) *wrapperspb.Int64Value {
	if number == nil {
		return nil
	}
	return wrapperspb.Int64(number.GetValue())
}

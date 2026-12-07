package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestTokenLookupsUseControlPoolWhenPrimarySaturated(t *testing.T) {
	ctx := context.Background()
	d, _ := guardedTestDB(
		t, HubSet,
		WithPoolRole(PoolForeground), WithMaxConns(1),
		WithRolePool(PoolControl, 1),
	)

	devHash := fmt.Sprintf("ctl-device-hash-%d", time.Now().UnixNano())
	pairHash := fmt.Sprintf("ctl-pair-hash-%d", time.Now().UnixNano())
	devID := fmt.Sprintf("dt_ctl_%d", time.Now().UnixNano())
	if err := d.CreateDeviceToken(ctx, DeviceToken{ID: devID, Name: "ctl", Kind: "phone", Role: "full"}, devHash); err != nil {
		t.Fatal(err)
	}
	if err := d.CreatePairToken(ctx, pairHash, time.Now().Add(time.Minute), "m1"); err != nil {
		t.Fatal(err)
	}

	// Saturate the sole primary/foreground connection.
	release := make(chan struct{})
	gone := holdTheOnlyConnection(t, d, release)
	defer func() {
		close(release)
		<-gone
	}()

	// Confirm the primary pool is blocked.
	fgCtx, fgCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer fgCancel()
	var probe int
	if err := d.pool.QueryRow(fgCtx, `SELECT 1`).Scan(&probe); err == nil {
		t.Fatal("expected foreground query to fail while sole primary connection is held")
	}

	// Auth token lookups must still succeed immediately on PoolControl.
	ctlCtx, ctlCancel := context.WithTimeout(ctx, 2*time.Second)
	defer ctlCancel()
	dt, err := d.DeviceTokenByHash(ctlCtx, devHash)
	if err != nil || dt == nil || dt.ID != devID {
		t.Fatalf("DeviceTokenByHash under primary saturation = (%+v, %v)", dt, err)
	}
	pt, err := d.PairTokenByHash(ctlCtx, pairHash)
	if err != nil || pt == nil || pt.MachineID != "m1" {
		t.Fatalf("PairTokenByHash under primary saturation = (%+v, %v)", pt, err)
	}
}

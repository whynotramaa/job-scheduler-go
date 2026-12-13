//go:build bench

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
)

// load submits jobs at a fixed rate against a running schedulerd, for the compose dashboard and E7-style overload.
func load(ctx context.Context, addr, queue, kind string, rate float64, d time.Duration) error {
	conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	client := jobschedv1.NewSchedulerServiceClient(conn)
	if d > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	payload := []byte(`{}`)
	if kind == "sleep" {
		payload = []byte(`{"ms":200}`)
	}
	tick := time.NewTicker(time.Duration(float64(time.Second) / rate))
	defer tick.Stop()
	sent, failed := 0, 0
	report := time.NewTicker(5 * time.Second)
	defer report.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintf(os.Stderr, "load: %d submitted, %d failed\n", sent, failed)
			return nil
		case <-report.C:
			fmt.Fprintf(os.Stderr, "load: %d submitted, %d failed\n", sent, failed)
		case <-tick.C:
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := client.SubmitJob(cctx, &jobschedv1.SubmitJobRequest{Queue: queue, Kind: kind, Payload: payload})
			cancel()
			if err != nil {
				if dl, ok := ctx.Deadline(); ctx.Err() != nil || (ok && !time.Now().Before(dl)) {
					continue
				}
				failed++
				fmt.Fprintf(os.Stderr, "load: submit: %v\n", err)
			} else {
				sent++
			}
		}
	}
}

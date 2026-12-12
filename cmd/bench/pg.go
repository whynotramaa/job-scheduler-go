//go:build bench

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whynotramaa/jobsched/internal/store"
)

const pgImage = "mirror.gcr.io/library/postgres:18-alpine"

type pg struct {
	name string
	port int
	seq  int
}

func startPG(ctx context.Context) (*pg, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	p := &pg{name: fmt.Sprintf("jobsched-bench-%d", os.Getpid()), port: port}
	args := []string{
		"run", "-d", "--rm", "--name", p.name, "-e", "POSTGRES_PASSWORD=pg", "-p", "127.0.0.1:" + strconv.Itoa(port) + ":5432",
		"--shm-size=1g", pgImage, "postgres", "-c", "shared_preload_libraries=pg_stat_statements",
		"-c", "max_connections=400", "-c", "shared_buffers=1GB", "-c", "synchronous_commit=on",
	}
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil { // #nosec G204 -- fixed args
		return nil, fmt.Errorf("docker run: %w: %s", err, out)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		pool, err := pgxpool.New(ctx, p.dsn("postgres"))
		if err == nil {
			err = pool.Ping(ctx)
			pool.Close()
		}
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			p.stop(ctx)
			return nil, fmt.Errorf("postgres did not start: %w", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	return p, nil
}

func (p *pg) dsn(db string) string {
	return fmt.Sprintf("postgres://postgres:pg@127.0.0.1:%d/%s?sslmode=disable", p.port, db)
}

func (p *pg) stop(ctx context.Context) {
	_ = exec.CommandContext(context.WithoutCancel(ctx), "docker", "rm", "-f", p.name).Run() // #nosec G204 -- fixed args
}

// freshDB creates and migrates a new database and returns a pool to it.
func (p *pg) freshDB(ctx context.Context, maxConns int32) (*pgxpool.Pool, string, error) {
	p.seq++
	name := fmt.Sprintf("bench_%d", p.seq)
	admin, err := pgxpool.New(ctx, p.dsn("postgres"))
	if err != nil {
		return nil, "", err
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return nil, "", err
	}
	pool, err := store.OpenPool(ctx, store.PoolConfig{DSN: p.dsn(name), MaxConns: maxConns, StatementTimeout: 30 * time.Second, IdleInTxTimeout: 30 * time.Second})
	if err != nil {
		return nil, "", err
	}
	if err := store.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, "", err
	}
	if _, err := pool.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"); err != nil {
		pool.Close()
		return nil, "", err
	}
	return pool, name, nil
}

// cpuSampler averages `docker stats` CPU% of the PostgreSQL container while running.
type cpuSampler struct {
	stop    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	samples []float64
}

func (p *pg) sampleCPU(ctx context.Context) *cpuSampler {
	s := &cpuSampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			out, err := exec.CommandContext(ctx, "docker", "stats", "--no-stream", "--format", "{{.CPUPerc}}", p.name).Output() // #nosec G204 -- fixed args
			if err == nil {
				v, perr := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(string(out)), "%"), 64)
				if perr == nil {
					s.mu.Lock()
					s.samples = append(s.samples, v)
					s.mu.Unlock()
				}
			}
			select {
			case <-s.stop:
				return
			case <-ctx.Done():
				return
			default:
			}
		}
	}()
	return s
}

func (s *cpuSampler) result() float64 {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.samples) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range s.samples {
		sum += v
	}
	return sum / float64(len(s.samples))
}

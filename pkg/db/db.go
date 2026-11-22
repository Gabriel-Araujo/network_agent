package db

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	dbMu  sync.Mutex
	dbPtr *DB
)

// OpenDB devolve o singleton do pool para o DSN dado. Se o DSN mudar entre
// chamadas ou se uma tentativa anterior falhou, uma nova conexão é tentada sem
// travar o processo em erro permanente.
func OpenDB(ctx context.Context, dsn string) (*DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("DATABASE_URL vazio: configure no .env")
	}

	dbMu.Lock()
	defer dbMu.Unlock()

	if dbPtr != nil && dbPtr.dsn == dsn && dbPtr.Pool != nil {
		return dbPtr, nil
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("abrindo pool pgx: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("abrindo pool pgx: %w", err)
	}

	dbPtr = &DB{Pool: pool, dsn: dsn}
	return dbPtr, nil
}

package db

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestOpenDBEmptyDSN(t *testing.T) {
	got, err := OpenDB(context.Background(), "")
	if err == nil {
		t.Fatalf("esperava erro para DSN vazio, recebeu %+v", got)
	}
	if !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("erro = %q, esperava menção a DATABASE_URL", err.Error())
	}
}

func TestOpenDBRetriesAfterFailure(t *testing.T) {
	// Reset singleton state for test isolation.
	dbMu.Lock()
	prev := dbPtr
	dbPtr = nil
	dbMu.Unlock()
	t.Cleanup(func() {
		dbMu.Lock()
		dbPtr = prev
		dbMu.Unlock()
	})

	// 1ª chamada falha por DSN sintaticamente inválido.
	if _, err := OpenDB(context.Background(), "postgres://[invalid-dsn"); err == nil {
		t.Fatal("1ª chamada: esperava erro para DSN inválido")
	}

	// 2ª chamada com DSN sintaticamente válido mas contexto já cancelado
	// deve efetivamente tentar abrir/pingar de novo (não ficar presa no erro
	// da 1ª chamada por causa de sync.Once).
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()
	<-ctx.Done()

	_, err := OpenDB(ctx, "postgres://user:pass@127.0.0.1:1/nonexistent?connect_timeout=1")
	if err == nil {
		t.Fatal("2ª chamada: esperava erro com contexto expirado")
	}
	if strings.Contains(err.Error(), "invalid-dsn") {
		t.Errorf("2ª chamada retornou erro envenenado da 1ª chamada: %v", err)
	}
	if dbPtr != nil {
		t.Errorf("dbPtr deveria continuar nil após falhas, mas está %+v", dbPtr)
	}
}

package orm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DataContract is a machine-readable, hashed database schema contract
// (Prisma ORM 8 contract.json equivalent) designed for startup/CI verification
// and reliable inspection by human developers and AI coding agents.
type DataContract struct {
	Version     string                    `json:"version"`
	Dialect     string                    `json:"dialect"`
	Hash        string                    `json:"hash"`
	GeneratedAt time.Time                 `json:"generated_at"`
	Tables      map[string]*ContractTable `json:"tables"`
}

// ContractTable captures the complete schema contract for a single database table.
type ContractTable struct {
	Name        string                     `json:"name"`
	Columns     map[string]*ContractColumn `json:"columns"`
	Indexes     map[string]string          `json:"indexes,omitempty"`
	RLSEnabled  bool                       `json:"rls_enabled,omitempty"`
	RLSPolicies []RLSPolicy                `json:"rls_policies,omitempty"`
}

// ContractColumn captures the contract shape for a single column.
type ContractColumn struct {
	Name          string `json:"name"`
	SQLType       string `json:"sql_type"`
	PrimaryKey    bool   `json:"primary_key,omitempty"`
	AutoIncrement bool   `json:"auto_increment,omitempty"`
	NotNull       bool   `json:"not_null,omitempty"`
	Unique        bool   `json:"unique,omitempty"`
	Default       string `json:"default,omitempty"`
	References    string `json:"references,omitempty"`
	OnDelete      string `json:"on_delete,omitempty"`
	IsVector      bool   `json:"is_vector,omitempty"`
	VectorDims    int    `json:"vector_dims,omitempty"`
}

// BuildContract compiles the given Go model structs into a deterministic, SHA-256-hashed DataContract.
func (e *Engine) BuildContract(models ...any) (*DataContract, error) {
	c := &DataContract{
		Version:     "1.0",
		Dialect:     e.dialect.Name(),
		GeneratedAt: time.Now().UTC(),
		Tables:      make(map[string]*ContractTable, len(models)),
	}
	for _, m := range models {
		s, err := SchemaOf(m)
		if err != nil {
			return nil, err
		}
		ct := &ContractTable{
			Name:        s.Table,
			Columns:     make(map[string]*ContractColumn, len(s.Columns)),
			Indexes:     make(map[string]string),
			RLSEnabled:  len(s.RLSPolicies) > 0,
			RLSPolicies: append([]RLSPolicy(nil), s.RLSPolicies...),
		}
		for _, col := range s.Columns {
			ct.Columns[col.Column] = &ContractColumn{
				Name:          col.Column,
				SQLType:       e.dialect.ColumnType(col),
				PrimaryKey:    col.PrimaryKey,
				AutoIncrement: col.AutoIncrement,
				NotNull:       col.NotNull,
				Unique:        col.Unique,
				Default:       col.Default,
				References:    col.References,
				OnDelete:      col.OnDelete,
				IsVector:      col.IsVector,
				VectorDims:    col.VectorDims,
			}
			if col.Index != "" {
				ct.Indexes[col.Index] = col.Column
			}
		}
		c.Tables[s.Table] = ct
	}
	c.Hash = computeContractHash(c)
	return c, nil
}

// computeContractHash produces a deterministic SHA-256 hash of dialect + tables (ignoring GeneratedAt).
func computeContractHash(c *DataContract) string {
	type canonical struct {
		Version string                    `json:"version"`
		Dialect string                    `json:"dialect"`
		Tables  map[string]*ContractTable `json:"tables"`
	}
	raw, _ := json.Marshal(canonical{
		Version: c.Version,
		Dialect: c.Dialect,
		Tables:  c.Tables,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ExportContractJSON compiles models into a DataContract and writes pretty-printed JSON to filePath.
func (e *Engine) ExportContractJSON(filePath string, models ...any) (*DataContract, error) {
	c, err := e.BuildContract(models...)
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filePath, append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseContractJSON loads a DataContract from JSON bytes and verifies its embedded hash if present.
func ParseContractJSON(data []byte) (*DataContract, error) {
	var c DataContract
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("orm: parse contract JSON: %w", err)
	}
	expected := computeContractHash(&c)
	if c.Hash != "" && c.Hash != expected {
		return nil, fmt.Errorf("orm: contract hash mismatch (file=%s computed=%s)", c.Hash, expected)
	}
	c.Hash = expected
	return &c, nil
}

// VerificationReport summarizes differences between a DataContract and a live database.
type VerificationReport struct {
	Valid          bool                `json:"valid"`
	ContractHash   string              `json:"contract_hash"`
	MissingTables  []string            `json:"missing_tables,omitempty"`
	MissingColumns map[string][]string `json:"missing_columns,omitempty"`
}

// Err returns nil if the live database satisfies the contract, or a descriptive error listing drift.
func (r *VerificationReport) Err() error {
	if r == nil || r.Valid {
		return nil
	}
	var parts []string
	if len(r.MissingTables) > 0 {
		parts = append(parts, "missing tables: "+strings.Join(r.MissingTables, ", "))
	}
	if len(r.MissingColumns) > 0 {
		tbls := make([]string, 0, len(r.MissingColumns))
		for t := range r.MissingColumns {
			tbls = append(tbls, t)
		}
		sort.Strings(tbls)
		for _, t := range tbls {
			parts = append(parts, fmt.Sprintf("table %s missing columns: %s", t, strings.Join(r.MissingColumns[t], ", ")))
		}
	}
	return fmt.Errorf("orm: database schema drift detected (%s)", strings.Join(parts, "; "))
}

// VerifyContract checks the live database's actual tables and columns against contract
// (Prisma ORM 8 `db verify` equivalent), catching missing tables or columns before traffic hits.
func (e *Engine) VerifyContract(ctx context.Context, contract *DataContract) (*VerificationReport, error) {
	if contract == nil {
		return nil, fmt.Errorf("orm: contract cannot be nil")
	}
	liveCols, err := e.introspectLiveColumns(ctx)
	if err != nil {
		return nil, err
	}

	report := &VerificationReport{
		Valid:          true,
		ContractHash:   contract.Hash,
		MissingColumns: make(map[string][]string),
	}

	tableNames := make([]string, 0, len(contract.Tables))
	for t := range contract.Tables {
		tableNames = append(tableNames, t)
	}
	sort.Strings(tableNames)

	for _, tbl := range tableNames {
		ct := contract.Tables[tbl]
		actualCols, exists := liveCols[strings.ToLower(tbl)]
		if !exists {
			report.Valid = false
			report.MissingTables = append(report.MissingTables, tbl)
			continue
		}
		colNames := make([]string, 0, len(ct.Columns))
		for c := range ct.Columns {
			colNames = append(colNames, c)
		}
		sort.Strings(colNames)
		for _, col := range colNames {
			if !actualCols[strings.ToLower(col)] {
				report.Valid = false
				report.MissingColumns[tbl] = append(report.MissingColumns[tbl], col)
			}
		}
	}
	if len(report.MissingColumns) == 0 {
		report.MissingColumns = nil
	}
	return report, nil
}

// VerifyModels is a convenience wrapper that builds a DataContract from models and verifies
// the live database against it in one call.
func (e *Engine) VerifyModels(ctx context.Context, models ...any) (*VerificationReport, error) {
	c, err := e.BuildContract(models...)
	if err != nil {
		return nil, err
	}
	return e.VerifyContract(ctx, c)
}

func (e *Engine) introspectLiveColumns(ctx context.Context) (map[string]map[string]bool, error) {
	live := make(map[string]map[string]bool)
	switch e.dialect.Name() {
	case "sqlite":
		rows, err := e.querySQL(ctx, "sqlite_master", "verify",
			"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
		if err != nil {
			return nil, fmt.Errorf("orm: introspect sqlite tables: %w", err)
		}
		var tables []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return nil, err
			}
			tables = append(tables, name)
		}
		_ = rows.Close()
		for _, tbl := range tables {
			cRows, err := e.querySQL(ctx, tbl, "verify", fmt.Sprintf("PRAGMA table_info(%s)", e.dialect.QuoteIdent(tbl)))
			if err != nil {
				return nil, err
			}
			colSet := make(map[string]bool)
			for cRows.Next() {
				var cid int
				var name, ctype string
				var notnull int
				var dflt any
				var pk int
				if err := cRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
					colSet[strings.ToLower(name)] = true
				}
			}
			_ = cRows.Close()
			live[strings.ToLower(tbl)] = colSet
		}
	case "mysql":
		rows, err := e.querySQL(ctx, "information_schema", "verify",
			"SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = DATABASE()")
		if err != nil {
			return nil, fmt.Errorf("orm: introspect mysql schema: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var tbl, col string
			if err := rows.Scan(&tbl, &col); err != nil {
				return nil, err
			}
			t := strings.ToLower(tbl)
			if live[t] == nil {
				live[t] = make(map[string]bool)
			}
			live[t][strings.ToLower(col)] = true
		}
	default: // postgres
		rows, err := e.querySQL(ctx, "information_schema", "verify",
			"SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = current_schema()")
		if err != nil {
			return nil, fmt.Errorf("orm: introspect postgres schema: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var tbl, col string
			if err := rows.Scan(&tbl, &col); err != nil {
				return nil, err
			}
			t := strings.ToLower(tbl)
			if live[t] == nil {
				live[t] = make(map[string]bool)
			}
			live[t][strings.ToLower(col)] = true
		}
	}
	return live, nil
}

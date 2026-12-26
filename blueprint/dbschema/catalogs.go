package dbschema

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
)

// Recognize only the literal list and inline CHECK grammar emitted by Forest.
// Other constraints stay in the database and are not copied as SQL.
var (
	sqliteEnum  = regexp.MustCompile(`CHECK \("([A-Za-z_][A-Za-z0-9_]*)" IN \(('[^']*(?:''[^']*)*'(?:, '[^']*(?:''[^']*)*')*)\)\)`)
	enumLiteral = regexp.MustCompile(`^'(?:[^']|'')*'`)
)

func enumLabels(list string) []string {
	var labels []string
	for {
		lit := enumLiteral.FindString(list)
		if !stringLiteral.MatchString(lit) {
			return nil
		}
		labels = append(labels, strings.ReplaceAll(lit[1:len(lit)-1], "''", "'"))
		list = strings.TrimSpace(list[len(lit):])
		if list == "" {
			return labels
		}
		if list[0] != ',' {
			return nil
		}
		list = strings.TrimSpace(list[1:])
	}
}

// SQLite PRAGMAs are queried as table-valued functions. Passing table names
// through parameters keeps even unusual identifiers out of SQL source.
func (c *catalog) sqlite(ctx context.Context, tx *sql.Tx) error {
	enums := map[string]map[string][]string{}
	err := scan(ctx, tx, `SELECT p.name, s.sql FROM pragma_table_list() p
		JOIN main.sqlite_schema s ON s.name=p.name AND s.type='table'
		WHERE p.schema='main' AND p.type='table' AND lower(substr(p.name,1,7))<>'sqlite_' ORDER BY p.name`, func(rows *sql.Rows) error {
		var table, ddl string
		if err := rows.Scan(&table, &ddl); err != nil || blueprint.IsReservedTable(table) {
			return err
		}
		enums[table] = map[string][]string{}
		for _, match := range sqliteEnum.FindAllStringSubmatch(ddl, -1) {
			enums[table][match[1]] = enumLabels(match[2])
		}
		return c.addTable(table)
	})
	if err != nil {
		return err
	}
	for _, table := range slices.Sorted(maps.Keys(c.byTable)) {
		name := c.byTable[table]
		err = scan(ctx, tx, `SELECT name, type, "notnull", dflt_value, pk, hidden,
			NOT EXISTS (SELECT 1 FROM pragma_index_list(?, 'main') WHERE origin='pk')
			FROM pragma_table_xinfo(?, 'main') ORDER BY pk, cid`, func(rows *sql.Rows) error {
			var field, native string
			var key, hidden int
			var required, rowid bool
			var def sql.NullString
			if err := rows.Scan(&field, &native, &required, &def, &key, &hidden, &rowid); err != nil {
				return err
			}
			if key > 0 {
				m := c.doc.Models[name]
				m.PrimaryKey = append(m.PrimaryKey, field)
				c.doc.Models[name] = m
			}
			auto := key == 1 && rowid && strings.EqualFold(native, "INTEGER")
			c.column(table, field, native, !required, auto, hidden != 0, def, enums[table][field])
			return nil
		}, table, table)
		if err != nil {
			return err
		}
		if err := c.indexes(ctx, tx, `SELECT ?, i.name, i."unique", x.name, i.partial OR x."desc"
			FROM pragma_index_list(?, 'main') i JOIN pragma_index_xinfo(i.name, 'main') x
			WHERE i.origin<>'pk' AND x.key=1 ORDER BY i.name, x.seqno`, table, table); err != nil {
			return err
		}
		if err := c.constraints(ctx, tx, `SELECT ?, id, 0, "from", "table", "to", on_update, on_delete, 0
			FROM pragma_foreign_key_list(?, 'main') ORDER BY id, seq`, table, table); err != nil {
			return err
		}
	}
	return nil
}

// current_schema() and DATABASE() scope all three catalog queries consistently.
// PostgreSQL attnums and MySQL ordinal positions preserve the declared pairing
// of composite foreign keys, even when the referenced column order differs.
func (c *catalog) postgres(ctx context.Context, tx *sql.Tx) error {
	const columns = `SELECT t.relname, a.attname, pg_catalog.format_type(a.atttypid,a.atttypmod),
		NOT a.attnotnull, a.attidentity <> '', a.attgenerated <> '',
		pg_catalog.pg_get_expr(d.adbin,d.adrelid),
		(SELECT pg_catalog.json_agg(e.enumlabel ORDER BY e.enumsortorder)::text
		 FROM pg_catalog.pg_enum e WHERE e.enumtypid=a.atttypid)
		FROM pg_catalog.pg_class t
		JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
		JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped
		LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid=t.oid AND d.adnum=a.attnum
		WHERE n.nspname=current_schema() AND t.relkind IN ('r','p') AND NOT t.relispartition
		ORDER BY t.relname,a.attnum`
	const indexes = `SELECT t.relname, i.relname, x.indisunique, a.attname,
		x.indpred IS NOT NULL OR NOT x.indisvalid OR am.amname<>'btree' OR x.indoption[k.pos-1] <> 0
		FROM pg_catalog.pg_index x
		JOIN pg_catalog.pg_class i ON i.oid=x.indexrelid
		JOIN pg_catalog.pg_am am ON am.oid=i.relam
		JOIN pg_catalog.pg_class t ON t.oid=x.indrelid
		JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
		CROSS JOIN LATERAL unnest(x.indkey) WITH ORDINALITY k(attnum,pos)
		LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=k.attnum
		WHERE n.nspname=current_schema() AND t.relkind IN ('r','p') AND NOT t.relispartition
		  AND NOT x.indisprimary AND k.pos<=x.indnkeyatts ORDER BY t.relname,i.relname,k.pos`
	const keys = `SELECT t.relname, x.oid, x.contype='p', a.attname, r.relname, b.attname,
		CASE x.confupdtype WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' WHEN 'r' THEN 'RESTRICT' ELSE 'NO ACTION' END,
		CASE x.confdeltype WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' WHEN 'r' THEN 'RESTRICT' ELSE 'NO ACTION' END,
		COALESCE(r.relnamespace<>t.relnamespace,false)
		FROM pg_catalog.pg_constraint x
		JOIN pg_catalog.pg_class t ON t.oid=x.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
		CROSS JOIN LATERAL unnest(x.conkey) WITH ORDINALITY k(attnum,pos)
		JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=k.attnum
		LEFT JOIN pg_catalog.pg_class r ON r.oid=x.confrelid
		LEFT JOIN pg_catalog.pg_attribute b ON b.attrelid=r.oid AND b.attnum=x.confkey[k.pos]
		WHERE n.nspname=current_schema() AND t.relkind IN ('r','p') AND NOT t.relispartition
		  AND x.contype IN ('p','f') ORDER BY t.relname,x.conname,x.oid,k.pos`
	return c.server(ctx, tx, columns, indexes, keys)
}

func (c *catalog) mysql(ctx context.Context, tx *sql.Tx) error {
	const columns = `SELECT c.TABLE_NAME, c.COLUMN_NAME, c.COLUMN_TYPE,
		c.IS_NULLABLE='YES', c.EXTRA LIKE '%auto_increment%', c.GENERATION_EXPRESSION<>'', c.COLUMN_DEFAULT, c.EXTRA
		FROM information_schema.COLUMNS c JOIN information_schema.TABLES t
		ON t.TABLE_SCHEMA=c.TABLE_SCHEMA AND t.TABLE_NAME=c.TABLE_NAME
		WHERE c.TABLE_SCHEMA=DATABASE() AND t.TABLE_TYPE='BASE TABLE'
		ORDER BY c.TABLE_NAME,c.ORDINAL_POSITION`
	const indexes = `SELECT TABLE_NAME, INDEX_NAME, NON_UNIQUE=0, COLUMN_NAME,
		SUB_PART IS NOT NULL OR INDEX_TYPE<>'BTREE' OR COALESCE(COLLATION='D',0)
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA=DATABASE() AND INDEX_NAME<>'PRIMARY'
		ORDER BY TABLE_NAME,INDEX_NAME,SEQ_IN_INDEX`
	const keys = `SELECT k.TABLE_NAME, k.CONSTRAINT_NAME, k.CONSTRAINT_NAME='PRIMARY', k.COLUMN_NAME,
		k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME, r.UPDATE_RULE, r.DELETE_RULE,
		COALESCE(k.REFERENCED_TABLE_SCHEMA<>k.TABLE_SCHEMA,0)
		FROM information_schema.KEY_COLUMN_USAGE k
		LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS r
		ON r.CONSTRAINT_SCHEMA=k.CONSTRAINT_SCHEMA AND r.TABLE_NAME=k.TABLE_NAME AND r.CONSTRAINT_NAME=k.CONSTRAINT_NAME
		WHERE k.TABLE_SCHEMA=DATABASE() AND (k.CONSTRAINT_NAME='PRIMARY' OR k.REFERENCED_TABLE_NAME IS NOT NULL)
		ORDER BY k.TABLE_NAME,k.CONSTRAINT_NAME,k.ORDINAL_POSITION`
	return c.server(ctx, tx, columns, indexes, keys)
}

func (c *catalog) server(ctx context.Context, tx *sql.Tx, columns, indexes, keys string) error {
	err := scan(ctx, tx, columns, func(rows *sql.Rows) error {
		var table, field, native string
		var nullable, auto, generated bool
		var def, extra sql.NullString
		if err := rows.Scan(&table, &field, &native, &nullable, &auto, &generated, &def, &extra); err != nil {
			return err
		}
		if blueprint.IsReservedTable(table) {
			return nil
		}
		if _, ok := c.byTable[table]; !ok {
			if err := c.addTable(table); err != nil {
				return err
			}
		}
		auto = auto || (c.doc.Database == "postgres" && strings.HasPrefix(def.String, "nextval("))
		var labels []string
		if c.doc.Database == "postgres" && extra.Valid {
			if err := json.Unmarshal([]byte(extra.String), &labels); err != nil {
				return err
			}
			def.String = strings.TrimSuffix(def.String, "::"+native)
		}
		if c.doc.Database == "mysql" {
			if strings.HasPrefix(native, "enum(") && strings.HasSuffix(native, ")") {
				labels = enumLabels(native[5 : len(native)-1])
			}
			if strings.Contains(extra.String, "DEFAULT_GENERATED") && def.Valid && !validDefault(def.String) && !strings.EqualFold(def.String, "CURRENT_TIMESTAMP()") {
				c.warn("%s.%s default omitted (unsupported expression)", table, field)
				def.Valid = false
			}
		}
		c.column(table, field, native, nullable, auto, generated, def, labels)
		return nil
	})
	if err != nil {
		return err
	}
	if err := c.indexes(ctx, tx, indexes); err != nil {
		return err
	}
	return c.constraints(ctx, tx, keys)
}

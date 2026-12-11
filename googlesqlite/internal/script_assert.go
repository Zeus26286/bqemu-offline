package internal

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"

	googlesql "github.com/goccy/go-googlesql"
)

// ASSERT expression [AS description]
//
// The analyzer resolves ResolvedAssertStmt, but the statement only has
// meaning at run time: per debugging-statements.md it succeeds when
// expression is TRUE and fails with an error carrying description when
// it is FALSE or NULL. The driver evaluates expression through the
// regular query path when the script reaches the statement, the way
// IF conditions are evaluated (script_control.go), so it sees the
// current script variables, tables and @@row_count.

// assertStmtAction runs one ASSERT statement.
type assertStmtAction struct {
	a *Analyzer
	// exprText is the text of expression.
	exprText string
	// description is the AS description, "" when absent.
	description    string
	hasDescription bool
	env            scriptEnv
}

func (a *Analyzer) newAssertAction(s *googlesql.ASTAssertStatement, query string, env scriptEnv) (*assertStmtAction, error) {
	expr, err := s.Expr()
	if err != nil || expr == nil {
		return nil, fmt.Errorf("ASSERT: failed to read the expression: %w", err)
	}
	text, ok := nodeText(expr, query)
	if !ok || text == "" {
		return nil, errors.New("ASSERT: failed to read the expression")
	}
	action := &assertStmtAction{a: a, exprText: text, env: env}
	desc, err := s.Description()
	if err != nil {
		return nil, fmt.Errorf("ASSERT: failed to read the description: %w", err)
	}
	if desc != nil {
		v, err := desc.StringValue()
		if err != nil {
			return nil, fmt.Errorf("ASSERT: failed to read the description: %w", err)
		}
		action.description, action.hasDescription = v, true
	}
	return action, nil
}

func (a *assertStmtAction) exec(ctx context.Context, conn *Conn) error {
	val, typ, err := a.a.evalScriptValue(ctx, conn, "SELECT ("+a.exprText+")", a.env)
	if err != nil {
		return fmt.Errorf("ASSERT: %w", err)
	}
	if typ == nil || typ.Kind != int(googlesql.TypeKindTypeBool) {
		// A bare NULL literal is typed INT64 in a SELECT list but
		// coerces to BOOL in a condition, so let a condition decide
		// whether a NULL result has a usable type.
		if val == nil {
			if _, _, err := a.a.evalScriptValue(ctx, conn, "SELECT CASE WHEN ("+a.exprText+") THEN 1 END", a.env); err == nil {
				return a.fail()
			}
		}
		name := "unknown"
		if typ != nil {
			if n, ok := scriptTypeSQL(typ); ok {
				name = n
			}
		}
		return fmt.Errorf("ASSERT expression must be of type BOOL, got %s", name)
	}
	if val != nil {
		ok, err := val.ToBool()
		if err != nil {
			return fmt.Errorf("ASSERT: %w", err)
		}
		if ok {
			return nil
		}
	}
	return a.fail()
}

// fail returns the error of an assertion that does not hold: the
// description when there is one.
func (a *assertStmtAction) fail() error {
	if a.hasDescription {
		return errors.New(a.description)
	}
	return fmt.Errorf("assertion failed: %s", a.exprText)
}

// Prepare runs the assertion now: a prepared script has nothing to
// bind into it, and the statements after it must not run when it
// fails.
func (a *assertStmtAction) Prepare(ctx context.Context, conn *Conn) (driver.Stmt, error) {
	if err := a.exec(ctx, conn); err != nil {
		return nil, err
	}
	return nil, nil
}

func (a *assertStmtAction) ExecContext(ctx context.Context, conn *Conn) (driver.Result, error) {
	if err := a.exec(ctx, conn); err != nil {
		return nil, err
	}
	return &Result{conn: conn}, nil
}

func (a *assertStmtAction) QueryContext(ctx context.Context, conn *Conn) (*Rows, error) {
	if err := a.exec(ctx, conn); err != nil {
		return nil, err
	}
	return &Rows{conn: conn}, nil
}

func (a *assertStmtAction) Args() []any { return nil }

func (a *assertStmtAction) Cleanup(context.Context, *Conn) error { return nil }

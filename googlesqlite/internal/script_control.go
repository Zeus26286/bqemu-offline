package internal

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sort"
	"strings"

	googlesql "github.com/goccy/go-googlesql"

	"github.com/goccy/googlesqlite/internal/value"
)

// Procedural-language control flow (IF / CASE / WHILE / LOOP / REPEAT /
// FOR ... IN / BREAK / CONTINUE / BEGIN ... END).
//
// The upstream analyzer refuses these statements: they are not
// subclasses of ResolvedStatement, and go-googlesql does not expose the
// upstream script executor. The driver therefore interprets them
// itself, on top of the statement actions used for every other
// statement:
//
//   - A condition (IF / ELSEIF / WHILE / UNTIL / CASE WHEN) is evaluated
//     through the regular query path when the script reaches it, so it
//     sees the current value of every script variable and every table.
//
//   - The statements of the branch or loop body that runs are built and
//     executed in order each time they run, exactly like top-level
//     statements. DECLARE / SET inside a body update Conn.scriptVars, so
//     the statements after the block see the new values.
//
//   - BREAK / LEAVE and CONTINUE / ITERATE unwind to the innermost loop,
//     or to the loop or block carrying the label they name.

// maxScriptLoopIterations caps the iterations of a single loop so a
// script whose exit condition never becomes TRUE fails instead of
// hanging the connection forever.
const maxScriptLoopIterations = 1_000_000

// isScriptFlowStmt reports whether the driver runs stmt as procedural
// control flow.
func isScriptFlowStmt(stmt googlesql.ASTStatementNode) bool {
	switch stmt.(type) {
	case *googlesql.ASTIfStatement,
		*googlesql.ASTCaseStatement,
		*googlesql.ASTWhileStatement,
		*googlesql.ASTRepeatStatement,
		*googlesql.ASTForInStatement,
		*googlesql.ASTBreakStatement,
		*googlesql.ASTContinueStatement,
		*googlesql.ASTBreakContinueStatement,
		*googlesql.ASTBeginEndBlock:
		return true
	}
	return false
}

// scriptJump is how BREAK / CONTINUE unwind the Go call stack up to the
// loop (or labeled block) they target.
type scriptJump struct {
	isBreak bool
	label   string // lower-cased, "" for the innermost loop
	keyword string
}

func (j *scriptJump) Error() string {
	if j.label != "" {
		return fmt.Sprintf("%s %s: no enclosing loop or block with that label", j.keyword, j.label)
	}
	return fmt.Sprintf("%s is only allowed inside a loop", j.keyword)
}

// scriptControlStmtAction runs one top-level procedural statement.
type scriptControlStmtAction struct {
	b    *scriptBuilder
	stmt googlesql.ASTStatementNode
	args []driver.NamedValue

	done   bool
	result driver.Result
	rows   *Rows
	// actions are the statement actions the block ran; they are
	// cleaned up with the block.
	actions []StmtAction
}

func (a *scriptControlStmtAction) run(ctx context.Context, conn *Conn, query bool) error {
	if a.done {
		return nil
	}
	a.done = true
	x := &scriptExecutor{
		b:          &scriptBuilder{a: a.b.a, conn: conn, query: a.b.query, funcMap: a.b.funcMap, tvfMap: a.b.tvfMap, inScript: true, keep: a.b.keep},
		conn:       conn,
		query:      query,
		args:       a.args,
		positional: positionalParamOffsets(a.stmt),
	}
	err := x.runStmt(ctx, a.stmt)
	a.actions = x.actions
	a.result = x.result
	a.rows = x.rows
	var jump *scriptJump
	if errors.As(err, &jump) {
		return jump
	}
	return err
}

func (a *scriptControlStmtAction) Prepare(ctx context.Context, conn *Conn) (driver.Stmt, error) {
	// A prepared script still has to see what the block did when its
	// later statements are analyzed, so the block runs now.
	if err := a.run(ctx, conn, false); err != nil {
		return nil, err
	}
	return nil, nil
}

func (a *scriptControlStmtAction) ExecContext(ctx context.Context, conn *Conn) (driver.Result, error) {
	if err := a.run(ctx, conn, false); err != nil {
		return nil, err
	}
	if a.result != nil {
		return a.result, nil
	}
	return &Result{conn: conn}, nil
}

func (a *scriptControlStmtAction) QueryContext(ctx context.Context, conn *Conn) (*Rows, error) {
	if err := a.run(ctx, conn, true); err != nil {
		return nil, err
	}
	if a.rows != nil {
		return a.rows, nil
	}
	return &Rows{conn: conn}, nil
}

func (a *scriptControlStmtAction) Args() []any { return nil }

func (a *scriptControlStmtAction) Cleanup(ctx context.Context, conn *Conn) error {
	eg := new(ErrorGroup)
	for _, action := range a.actions {
		eg.Add(action.Cleanup(ctx, conn))
	}
	a.actions = nil
	if eg.HasError() {
		return eg
	}
	return nil
}

// scriptExecutor interprets one procedural statement and everything
// nested in it.
type scriptExecutor struct {
	b     *scriptBuilder
	conn  *Conn
	query bool // QueryContext (true) or ExecContext (false)
	args  []driver.NamedValue
	// positional holds the byte offsets of the positional parameters
	// of the top-level statement, in order. nil when the statement
	// uses none: every nested statement then gets all of args.
	positional []int

	result  driver.Result
	rows    *Rows
	actions []StmtAction
}

// argsFor returns the query arguments the text range of node owns.
func (x *scriptExecutor) argsFor(node googlesql.ASTNode) []driver.NamedValue {
	if len(x.positional) == 0 {
		return x.args
	}
	from, to, ok := nodeByteRange(node)
	if !ok {
		return x.args
	}
	var out []driver.NamedValue
	for i, off := range x.positional {
		if off >= from && off < to && i < len(x.args) {
			out = append(out, x.args[i])
		}
	}
	return out
}

func (x *scriptExecutor) env(node googlesql.ASTNode) scriptEnv {
	return scriptEnv{funcMap: x.b.funcMap, tvfMap: x.b.tvfMap, args: x.argsFor(node)}
}

// runList runs the statements of a body in order.
func (x *scriptExecutor) runList(ctx context.Context, list *googlesql.ASTStatementList) error {
	if list == nil {
		return nil
	}
	declared := map[string]bool{}
	for _, stmt := range collectStatementsFromList(list) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if isScriptFlowStmt(stmt) {
			if err := x.runStmt(ctx, stmt); err != nil {
				return err
			}
			continue
		}
		if err := x.runSimple(ctx, stmt, declared); err != nil {
			return err
		}
	}
	return nil
}

// runSimple runs a statement that is not control flow through the same
// action path as a top-level statement.
func (x *scriptExecutor) runSimple(ctx context.Context, stmt googlesql.ASTStatementNode, declared map[string]bool) error {
	actionFunc, err := x.b.actionFunc(ctx, stmt, x.argsFor(stmt), declared)
	if err != nil {
		return err
	}
	action, err := actionFunc()
	if err != nil {
		return err
	}
	x.actions = append(x.actions, action)
	if !x.query {
		r, err := action.ExecContext(ctx, x.conn)
		if err != nil {
			return err
		}
		x.conn.StatementDone(action)
		x.result = r
		return nil
	}
	rows, err := action.QueryContext(ctx, x.conn)
	if err != nil {
		return err
	}
	x.conn.StatementDone(action)
	// Only the rows of the last statement are returned; release the
	// ones a previous statement (e.g. an earlier loop iteration)
	// produced.
	if x.rows != nil && x.rows != rows && x.rows.rows != nil {
		_ = x.rows.rows.Close()
	}
	x.rows = rows
	return nil
}

func (x *scriptExecutor) runStmt(ctx context.Context, stmt googlesql.ASTStatementNode) error {
	switch s := stmt.(type) {
	case *googlesql.ASTIfStatement:
		return x.runIf(ctx, s)
	case *googlesql.ASTCaseStatement:
		return x.runCase(ctx, s)
	case *googlesql.ASTWhileStatement:
		return x.runWhile(ctx, s)
	case *googlesql.ASTRepeatStatement:
		return x.runRepeat(ctx, s)
	case *googlesql.ASTForInStatement:
		return x.runForIn(ctx, s)
	case *googlesql.ASTBeginEndBlock:
		return x.runBlock(ctx, s)
	case *googlesql.ASTBreakStatement:
		return newScriptJump(s.ASTBreakContinueStatement)
	case *googlesql.ASTContinueStatement:
		return newScriptJump(s.ASTBreakContinueStatement)
	case *googlesql.ASTBreakContinueStatement:
		return newScriptJump(s)
	}
	if isScriptControlStmt(stmt) {
		// RAISE / RETURN / CALL: accepted as no-ops.
		return nil
	}
	return x.runSimple(ctx, stmt, map[string]bool{})
}

func newScriptJump(s *googlesql.ASTBreakContinueStatement) error {
	kw, err := s.Keyword()
	if err != nil {
		return fmt.Errorf("BREAK / CONTINUE: failed to read the keyword: %w", err)
	}
	j := &scriptJump{}
	switch kw {
	case googlesql.ASTBreakContinueStatementEnums_BreakContinueKeywordBreak:
		j.isBreak, j.keyword = true, "BREAK"
	case googlesql.ASTBreakContinueStatementEnums_BreakContinueKeywordLeave:
		j.isBreak, j.keyword = true, "LEAVE"
	case googlesql.ASTBreakContinueStatementEnums_BreakContinueKeywordContinue:
		j.keyword = "CONTINUE"
	case googlesql.ASTBreakContinueStatementEnums_BreakContinueKeywordIterate:
		j.keyword = "ITERATE"
	default:
		return fmt.Errorf("unsupported BREAK / CONTINUE keyword %v", kw)
	}
	j.label = labelName(m1(s.Label()))
	return j
}

// labelName returns the lower-cased name of label, or "".
func labelName(label *googlesql.ASTLabel) string {
	if label == nil {
		return ""
	}
	ident, err := label.Name()
	if err != nil || ident == nil {
		return ""
	}
	name, err := ident.GetAsString()
	if err != nil {
		return ""
	}
	return strings.ToLower(name)
}

// exprText returns the SQL text of expr.
func (x *scriptExecutor) exprText(expr googlesql.ASTNode, what string) (string, error) {
	text, ok := nodeText(expr, x.b.query)
	if !ok || text == "" {
		return "", fmt.Errorf("%s: failed to read the expression", what)
	}
	return text, nil
}

// selectBranch evaluates `CASE <subject> WHEN c1 THEN 1 WHEN c2 THEN 2
// ... ELSE 0 END` and returns the 1-based index of the first branch
// whose condition holds, or 0. A NULL condition does not hold, as in
// GoogleSQL. subject is nil for a searched CASE / IF.
func (x *scriptExecutor) selectBranch(ctx context.Context, owner googlesql.ASTNode, subject googlesql.ASTNode, conds []googlesql.ASTNode, what string) (int, error) {
	if len(conds) == 0 {
		return 0, nil
	}
	var sb strings.Builder
	sb.WriteString("SELECT CASE")
	if subject != nil {
		text, err := x.exprText(subject, what)
		if err != nil {
			return 0, err
		}
		sb.WriteString(" (" + text + ")")
	}
	for i, cond := range conds {
		text, err := x.exprText(cond, what)
		if err != nil {
			return 0, err
		}
		fmt.Fprintf(&sb, " WHEN (%s) THEN %d", text, i+1)
	}
	sb.WriteString(" ELSE 0 END")
	// The arguments of the subject and conditions, in text order.
	var args []driver.NamedValue
	if len(x.positional) == 0 {
		args = x.args
	} else {
		if subject != nil {
			args = append(args, x.argsFor(subject)...)
		}
		for _, cond := range conds {
			args = append(args, x.argsFor(cond)...)
		}
	}
	env := scriptEnv{funcMap: x.b.funcMap, tvfMap: x.b.tvfMap, args: args}
	val, _, err := x.b.a.evalScriptValue(ctx, x.conn, sb.String(), env)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	if val == nil {
		return 0, nil
	}
	idx, err := val.ToInt64()
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	return int(idx), nil
}

// evalCondition evaluates a boolean condition; NULL is false.
func (x *scriptExecutor) evalCondition(ctx context.Context, cond googlesql.ASTNode, what string) (bool, error) {
	idx, err := x.selectBranch(ctx, cond, nil, []googlesql.ASTNode{cond}, what)
	if err != nil {
		return false, err
	}
	return idx == 1, nil
}

func (x *scriptExecutor) runIf(ctx context.Context, s *googlesql.ASTIfStatement) error {
	cond, err := s.Condition()
	if err != nil || cond == nil {
		return fmt.Errorf("IF: failed to read the condition: %w", err)
	}
	conds := []googlesql.ASTNode{cond}
	thenList, err := s.ThenList()
	if err != nil {
		return fmt.Errorf("IF: failed to read the THEN body: %w", err)
	}
	bodies := []*googlesql.ASTStatementList{thenList}
	if elseifs, err := s.ElseifClauses(); err == nil && elseifs != nil {
		num, err := elseifs.NumChildren()
		if err != nil {
			return fmt.Errorf("IF: failed to read the ELSEIF clauses: %w", err)
		}
		for i := range num {
			clause, err := elseifs.ElseifClauses(i)
			if err != nil || clause == nil {
				return fmt.Errorf("IF: failed to read ELSEIF clause %d: %w", i+1, err)
			}
			c, err := clause.Condition()
			if err != nil || c == nil {
				return fmt.Errorf("ELSEIF: failed to read the condition: %w", err)
			}
			body, err := clause.Body()
			if err != nil {
				return fmt.Errorf("ELSEIF: failed to read the body: %w", err)
			}
			conds = append(conds, c)
			bodies = append(bodies, body)
		}
	}
	idx, err := x.selectBranch(ctx, s, nil, conds, "IF")
	if err != nil {
		return err
	}
	if idx >= 1 && idx <= len(bodies) {
		return x.runList(ctx, bodies[idx-1])
	}
	elseList, err := s.ElseList()
	if err != nil {
		return fmt.Errorf("IF: failed to read the ELSE body: %w", err)
	}
	return x.runList(ctx, elseList)
}

func (x *scriptExecutor) runCase(ctx context.Context, s *googlesql.ASTCaseStatement) error {
	var subject googlesql.ASTNode
	if expr, err := s.Expression(); err == nil && expr != nil {
		subject = expr
	}
	clauses, err := s.WhenThenClauses()
	if err != nil || clauses == nil {
		return fmt.Errorf("CASE: failed to read the WHEN clauses: %w", err)
	}
	num, err := clauses.NumChildren()
	if err != nil {
		return fmt.Errorf("CASE: failed to read the WHEN clauses: %w", err)
	}
	conds := make([]googlesql.ASTNode, 0, num)
	bodies := make([]*googlesql.ASTStatementList, 0, num)
	for i := range num {
		clause, err := clauses.WhenThenClauses(i)
		if err != nil || clause == nil {
			return fmt.Errorf("CASE: failed to read WHEN clause %d: %w", i+1, err)
		}
		c, err := clause.Condition()
		if err != nil || c == nil {
			return fmt.Errorf("CASE: failed to read a WHEN condition: %w", err)
		}
		body, err := clause.Body()
		if err != nil {
			return fmt.Errorf("CASE: failed to read a THEN body: %w", err)
		}
		conds = append(conds, c)
		bodies = append(bodies, body)
	}
	idx, err := x.selectBranch(ctx, s, subject, conds, "CASE")
	if err != nil {
		return err
	}
	if idx >= 1 && idx <= len(bodies) {
		return x.runList(ctx, bodies[idx-1])
	}
	elseList, err := s.ElseList()
	if err != nil {
		return fmt.Errorf("CASE: failed to read the ELSE body: %w", err)
	}
	return x.runList(ctx, elseList)
}

// loopStep runs one iteration of a loop body and reports whether the
// loop must stop. A BREAK / CONTINUE aimed at an outer loop is
// returned as the error.
func (x *scriptExecutor) loopStep(ctx context.Context, label string, body *googlesql.ASTStatementList) (stop bool, err error) {
	err = x.runList(ctx, body)
	if err == nil {
		return false, nil
	}
	var jump *scriptJump
	if !errors.As(err, &jump) {
		return true, err
	}
	if jump.label != "" && jump.label != label {
		return true, jump
	}
	return jump.isBreak, nil
}

func (x *scriptExecutor) checkIterations(n int, what string) error {
	if n >= maxScriptLoopIterations {
		return fmt.Errorf("%s: exceeded %d iterations", what, maxScriptLoopIterations)
	}
	return nil
}

// runWhile runs `WHILE cond DO ... END WHILE` and `LOOP ... END LOOP`
// (a WHILE without a condition).
func (x *scriptExecutor) runWhile(ctx context.Context, s *googlesql.ASTWhileStatement) error {
	cond, _ := s.Condition()
	body, err := s.Body()
	if err != nil {
		return fmt.Errorf("WHILE: failed to read the body: %w", err)
	}
	label := labelName(m1(s.Label()))
	what := "WHILE"
	if cond == nil {
		what = "LOOP"
	}
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := x.checkIterations(n, what); err != nil {
			return err
		}
		if cond != nil {
			ok, err := x.evalCondition(ctx, cond, what)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
		stop, err := x.loopStep(ctx, label, body)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
	}
}

// runRepeat runs `REPEAT ... UNTIL cond END REPEAT`: the body runs at
// least once, and the loop ends once cond is TRUE.
func (x *scriptExecutor) runRepeat(ctx context.Context, s *googlesql.ASTRepeatStatement) error {
	body, err := s.Body()
	if err != nil {
		return fmt.Errorf("REPEAT: failed to read the body: %w", err)
	}
	until, err := s.UntilClause()
	if err != nil || until == nil {
		return fmt.Errorf("REPEAT: failed to read the UNTIL clause: %w", err)
	}
	cond, err := until.Condition()
	if err != nil || cond == nil {
		return fmt.Errorf("REPEAT: failed to read the UNTIL condition: %w", err)
	}
	label := labelName(m1(s.Label()))
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := x.checkIterations(n, "REPEAT"); err != nil {
			return err
		}
		stop, err := x.loopStep(ctx, label, body)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
		ok, err := x.evalCondition(ctx, cond, "REPEAT")
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
}

// runForIn runs `FOR var IN (query) DO ... END FOR`: var is a STRUCT
// holding one row of the query on each iteration.
func (x *scriptExecutor) runForIn(ctx context.Context, s *googlesql.ASTForInStatement) error {
	ident, err := s.Variable()
	if err != nil || ident == nil {
		return fmt.Errorf("FOR: failed to read the loop variable: %w", err)
	}
	name, err := ident.GetAsString()
	if err != nil {
		return fmt.Errorf("FOR: failed to read the loop variable: %w", err)
	}
	q, err := s.Query()
	if err != nil || q == nil {
		return fmt.Errorf("FOR %s: failed to read the query: %w", name, err)
	}
	qText, err := x.exprText(q, "FOR "+name)
	if err != nil {
		return err
	}
	body, err := s.Body()
	if err != nil {
		return fmt.Errorf("FOR %s: failed to read the body: %w", name, err)
	}
	label := labelName(m1(s.Label()))
	sel := "SELECT ARRAY(SELECT AS STRUCT * FROM (" + qText + "))"
	val, typ, err := x.b.a.evalScriptValue(ctx, x.conn, sel, x.env(q))
	if err != nil {
		return fmt.Errorf("FOR %s: %w", name, err)
	}
	var elems []value.Value
	if val != nil {
		arr, err := val.ToArray()
		if err != nil {
			return fmt.Errorf("FOR %s: %w", name, err)
		}
		elems = arr.Values
	}
	// The loop variable only lives inside the loop.
	prev, hadPrev := x.conn.ScriptVariable(name)
	defer func() {
		if hadPrev {
			x.conn.SetScriptVariable(name, prev)
		} else {
			x.conn.deleteScriptVariable(name)
		}
	}()
	for _, elem := range elems {
		if err := ctx.Err(); err != nil {
			return err
		}
		lit, err := scriptLiteral(elem, typ.ElementType)
		if err != nil {
			return fmt.Errorf("FOR %s: %w", name, err)
		}
		x.conn.SetScriptVariable(name, lit)
		stop, err := x.loopStep(ctx, label, body)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
	}
	return nil
}

// runBlock runs a nested `[label:] BEGIN ... END` block. `LEAVE label`
// exits it.
func (x *scriptExecutor) runBlock(ctx context.Context, s *googlesql.ASTBeginEndBlock) error {
	list, err := s.StatementListNode()
	if err != nil {
		return fmt.Errorf("BEGIN: failed to read the body: %w", err)
	}
	err = x.runList(ctx, list)
	var jump *scriptJump
	if errors.As(err, &jump) && jump.isBreak && jump.label != "" && jump.label == labelName(m1(s.Label())) {
		return nil
	}
	return err
}

// positionalParamOffsets returns the byte offsets of the positional
// query parameters in stmt, in text order.
func positionalParamOffsets(stmt googlesql.ASTStatementNode) []int {
	var offsets []int
	_ = astWalk(stmt, func(node googlesql.ASTNode) error {
		p, ok := node.(*googlesql.ASTParameterExpr)
		if !ok || m1(p.Position()) <= 0 {
			return nil
		}
		if from, _, ok := nodeByteRange(p); ok {
			offsets = append(offsets, from)
		}
		return nil
	})
	sort.Ints(offsets)
	return offsets
}

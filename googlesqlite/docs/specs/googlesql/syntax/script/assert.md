---
name: ASSERT
dialect: googlesql
category: syntax/script
status: implemented
source_url: docs/third_party/googlesql-docs/debugging-statements.md
upstream_url: https://github.com/google/googlesql/blob/master/docs/debugging-statements.md
last_synced: 2026-05-12
testdata: testdata/specs/googlesql/syntax/script/assert.yaml
---

# `ASSERT`

## Summary

`ASSERT expression [AS 'description']` evaluates the expression when the script reaches the statement. When it is `TRUE` the statement succeeds without a result; when it is `FALSE` or `NULL` the statement fails, and the script with it, with an error carrying the description. The expression sees the current script variables, tables and `@@row_count`, so `UPDATE ...; ASSERT @@row_count = 1 AS '...'` guards a DML statement.

## Signatures

See the upstream reference linked at the bottom of this spec.

## Behavior

See the upstream reference linked at the bottom of this spec.

## Examples

See the upstream reference linked at the bottom of this spec and the testdata YAML.

## Edge cases

Covered by the testdata YAML linked in the frontmatter.

## Reference (upstream)

See the `upstream_url` and `source_url` fields in this spec's frontmatter.

## References

Apache 2.0 derivative of `docs/third_party/googlesql-docs/debugging-statements.md`.

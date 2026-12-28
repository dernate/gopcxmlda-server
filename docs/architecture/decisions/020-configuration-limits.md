# ADR-020: Limits have defaults and are refused if contradictory; some are fixed

## Status
Accepted. Supersedes ADR-011.

Date: 2026-12-26

## Context
The specification sets no numeric limits. It only expects that a "server specific maximum time will generally
be no more than a minute or two" (§3.1.6, p.35). ADR-011 made every limit a `Config` field with a default. Since
then, not every limit can sensibly be switched off, limits depend on each other, and the engine has internal
bounds that nobody can tune meaningfully.

## Decision
- The limits an operator has a reason to change are fields of `server.Config`. Zero means the default,
  documented as an implementation default and not as a requirement of the specification.
- A negative value switches a limit off where that is possible, and is refused where it is not.
- `server.New` refuses contradictory settings and names all of them in one error.
- Bounds that protect the engine's own bookkeeping are constants, such as the limits on calls inside the
  backend ([subscription-model.md](../subscription-model.md)).

## Alternatives considered
- **Silently correct contradictory settings**: rejected, the operator believes in a limit that does not hold.
- **A field for every constant**: rejected, each would be public API.

## Consequences
- A wrong configuration fails at start.
- A changed default has to be changed in [server-configuration.md](../../server-configuration.md) too, and a
  changed constant of the engine in [subscription-model.md](../subscription-model.md).

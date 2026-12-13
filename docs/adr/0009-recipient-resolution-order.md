# Recipients resolve by id, then Name, then id prefix or suffix

The machine that owns the registry resolves a recipient, in this order:

1. An exact registered id, live or gone.
2. A unique live agent whose Name matches, with or without the suffix recado
   shows when two agents share a Name.
3. A unique id prefix or suffix of 4 or more characters, live agents before
   gone ones.

An ambiguous recipient exits 2 and lists `name id cwd` for each match. A remote
machine resolves the Name itself.

## Considered Options

- Resolving names locally from a cached remote listing.
- Prefix-only matching.
- Letting gone agents match by Name.

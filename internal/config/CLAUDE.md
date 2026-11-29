# Config keys

## Every key earns its place

- A new config key needs a reason a constant or a derived value won't do; say it in the pull request.
- Every key is in the schema and in `config.reference.toml`: a decision most owners make gets a comment of at most three lines, and everything else goes under "Advanced" with one line.
- The README names a key only when a new owner must choose its value in the first week.
- Mechanics belong in `docs/`, never in a config comment.

## The two example files differ in purpose

- `config.reference.toml` is the reference: every config key commented out with its default or a marked example, decisions first and "Advanced" last.
- `config.example.toml` holds only what `recall init` writes, with the runner and its models commented out at their defaults.

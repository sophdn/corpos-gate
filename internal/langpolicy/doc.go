// Package langpolicy implements the language-drift check: given a repo's
// parsed .language-policy.toml and a list of committed files with their git
// status, it decides for each file whether it is allowed (a governing primary
// language, a sanctioned platform carve-out, a sealed frozen tree, or a
// recorded exception) or a breach.
//
// The trigger is commitment. A one-off is never committed, so the policy never
// reasons about it. There is no analysis/disposable carve-out: a committed file
// is kept, so it is a primary language unless the platform forbids it.
//
// ## Intended use
//
// **Workflow served:** The language-drift check behind the
// `corpos-gate langpolicy` subcommand (cmd/corpos-gate), which runs it on its
// own in any repo, including one with no gate.yml (a Godot or Rust repo whose
// stack gate.yml cannot name).
//
// **Invocation pattern:** Parse(tomlBytes) returns a validated *Policy;
// Policy.Check(files) returns the non-OK Findings. The caller supplies the file
// set and each file's Added/Modified status (ParseNameStatus turns a `git diff
// --name-status` into it). Pure: no IO, so it is exercised with table data.
//
// **Success shape:** An empty Finding slice when every committed code file is
// covered. A Breach or FrozenViolation finding hard-fails the gate; an Advisory
// finding (a modified pre-existing breach) is reported but does not fail, which
// is how a repo is grandfathered until remediation.
//
// **Non-goals:** Does NOT read the toml or run git (the callers do); does NOT
// run a compiler or parse source — language is decided by file extension; does
// NOT track copies or promotions separately (the commitment trigger subsumes
// them, since a copy or a move is itself a new add).
package langpolicy

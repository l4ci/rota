echo "sections 06, 21 and 37 preserve their caller's project (#5626)"
TMP_SI="$(mktemp -d)"
(
  for section in 06_backlog.sh 21_loop.sh 37_knowledge_lifecycle.sh; do
    project="$TMP_SI/${section%.sh}"
    mkdir -p "$project/.rota"
    cd "$project"
    git init -q
    printf '# Parent backlog\n' > .rota/BACKLOG.md
    printf '{"active":[]}\n' > .rota/status.json
    printf '{"learn":{"verify":false}}\n' > .rota/config.json
    printf '# Parent knowledge\n' > .rota/KNOWLEDGE.md
    printf '# Parent instructions\n' > CLAUDE.md
    cp -R .rota "$TMP_SI/before-$section"
    cp CLAUDE.md "$TMP_SI/instructions-$section"
    source "$TESTDIR/sections/$section"
    diff -ru "$TMP_SI/before-$section" "$project/.rota" || fail "$section changed its caller's .rota state"
    cmp -s "$TMP_SI/instructions-$section" "$project/CLAUDE.md" || fail "$section changed its caller's instructions"
  done
)
rm -rf "$TMP_SI"
pass "sections 06, 21 and 37 leave pre-existing project state unchanged"

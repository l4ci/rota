echo "test isolation: inherited Git environment config (#5431)"

# Inject before entering the real setup seam, then commit with real Git. The
# clean case is a control; inherited signing must behave identically to it.
GIT_ISO="$(mktemp -d "$TMP/git-env-isolation.XXXXXX")"
for form in clean count parameters; do
  case "$form" in
    clean) config=() ;;
    count) config=(GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=commit.gpgsign GIT_CONFIG_VALUE_0=true GIT_CONFIG_KEY_1=gpg.program GIT_CONFIG_VALUE_1=/bin/false) ;;
    parameters) config=("GIT_CONFIG_PARAMETERS='commit.gpgsign=true' 'gpg.program=/bin/false'") ;;
  esac
  env "${config[@]}" bash -euc '
    . "$1"
    isolate_env "$2"
    git init -q "$2/repo"
    git -C "$2/repo" commit -q --allow-empty -m seed
    [ "$(git -C "$2/repo" log -1 --format=%G?)" = N ]
    # Deliberate config installed after setup still reaches Git children.
    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=scratch
    [ "$(git config user.name)" = scratch ]
    unset GIT_CONFIG_COUNT GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0
    export GIT_CONFIG_PARAMETERS="'"'"'user.name=parameters'"'"'"
    [ "$(git config user.name)" = parameters ]
  ' _ "$TESTDIR/lib/isolate.sh" "$GIT_ISO/$form" \
    || fail "isolate_env did not isolate $form config or preserve later overrides"
  pass "isolate_env ignores inherited $form config and preserves later environment config"
done

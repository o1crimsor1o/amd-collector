#!/usr/bin/env bash
# One-time, idempotent GitHub setup for the development → production flow
# and repository security. Re-running it converges to the same state.
#
#   scripts/setup-github.sh                    apply
#   DRY_RUN=1 scripts/setup-github.sh          print what would be done
#   REQUIRE_SIGNED_COMMITS=1 scripts/setup-github.sh
#
# Needs: gh (logged in as a repo admin: gh auth login), jq.
# Run it after pushing main and develop for the first time (see CONTRIBUTING.md).
set -euo pipefail

REPO=${REPO:-o1crimsor1o/amd-collector}
RELEASE_APPROVER=${RELEASE_APPROVER:-${REPO%%/*}}
REQUIRE_SIGNED_COMMITS=${REQUIRE_SIGNED_COMMITS:-0}
DRY_RUN=${DRY_RUN:-0}
RULESET_DIR=$(cd "$(dirname "$0")/../.github/rulesets" && pwd)

say() { printf '\n==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# api METHOD PATH [gh api args...]: read-only GETs always run; writes are
# printed instead of run when DRY_RUN=1.
api() {
	local method=$1 path=$2
	shift 2
	if [[ $DRY_RUN == 1 && $method != GET ]]; then
		printf 'DRY-RUN: gh api -X %s %s' "$method" "$path"
		printf ' %q' "$@"
		printf '\n'
		return 0
	fi
	gh api -X "$method" \
		-H "Accept: application/vnd.github+json" \
		-H "X-GitHub-Api-Version: 2022-11-28" \
		"repos/$REPO$path" "$@"
}

# api_json METHOD PATH JSON: send a JSON body.
api_json() {
	local method=$1 path=$2 body=$3
	if [[ $DRY_RUN == 1 ]]; then
		printf 'DRY-RUN: gh api -X %s %s <<< %s\n' "$method" "$path" "$(jq -c . <<<"$body")"
		return 0
	fi
	api "$method" "$path" --input - <<<"$body" >/dev/null
}

command -v gh >/dev/null || die "gh (GitHub CLI) is required"
command -v jq >/dev/null || die "jq is required"
# A real API call rather than 'gh auth status': it also works with tokens
# supplied by a credential helper or proxy.
gh api user --jq .login >/dev/null 2>&1 || gh api "repos/$REPO" --jq .id >/dev/null 2>&1 ||
	die "gh cannot reach the GitHub API: run 'gh auth login' first"

say "Checking access to $REPO"
admin=$(api GET "" --jq .permissions.admin)
[[ $admin == true ]] || die "you need admin rights on $REPO"
visibility=$(api GET "" --jq .visibility)
echo "visibility: $visibility"

say "Branches: main (production) and develop (development)"
main_sha=$(api GET /git/ref/heads/main --jq .object.sha 2>/dev/null) ||
	die "main does not exist yet: push it first (see CONTRIBUTING.md)"
if api GET /git/ref/heads/develop --jq .object.sha >/dev/null 2>&1; then
	echo "develop exists"
else
	echo "creating develop from main ($main_sha)"
	api_json POST /git/refs "$(jq -n --arg sha "$main_sha" '{ref: "refs/heads/develop", sha: $sha}')"
fi

say "Repository settings"
# develop is the default branch: clones, new PRs and Dependabot start there.
api_json PATCH "" '{
  "default_branch": "develop",
  "delete_branch_on_merge": true,
  "allow_merge_commit": true,
  "allow_squash_merge": true,
  "allow_rebase_merge": true,
  "allow_update_branch": true,
  "allow_auto_merge": false,
  "has_wiki": false,
  "has_projects": false
}'

say "Security features"
api PUT /vulnerability-alerts --silent || warn "could not enable Dependabot alerts"
api PUT /automated-security-fixes --silent || warn "could not enable Dependabot security updates"
api PUT /private-vulnerability-reporting --silent || warn "could not enable private vulnerability reporting"
if [[ $visibility == public ]]; then
	api_json PATCH "" '{
	  "security_and_analysis": {
	    "secret_scanning": {"status": "enabled"},
	    "secret_scanning_push_protection": {"status": "enabled"}
	  }
	}' || warn "could not enable secret scanning"
else
	warn "secret scanning on a private repo needs GitHub Advanced Security; skipped"
fi

say "GitHub Actions permissions"
# The default token is read-only and can't approve PRs; workflows ask for
# more per job (only Release's publish job writes).
api_json PUT /actions/permissions/workflow '{
  "default_workflow_permissions": "read",
  "can_approve_pull_request_reviews": false
}'
# Only GitHub-owned actions (actions/*, github/*) plus govulncheck may run.
api_json PUT /actions/permissions '{"enabled": true, "allowed_actions": "selected"}'
api_json PUT /actions/permissions/selected-actions '{
  "github_owned_allowed": true,
  "verified_allowed": false,
  "patterns_allowed": ["golang/govulncheck-action@*"]
}'

say "Environment: production (release approval gate)"
# The repo owner's ID is in the (repository-scoped) repo record; other users
# need the users/ endpoint.
if [[ $RELEASE_APPROVER == "${REPO%%/*}" ]]; then
	approver_id=$(api GET "" --jq .owner.id)
else
	approver_id=$(gh api "users/$RELEASE_APPROVER" --jq .id)
fi
[[ $approver_id =~ ^[0-9]+$ ]] || die "could not resolve the user ID of $RELEASE_APPROVER"
api_json PUT /environments/production "$(jq -n --argjson id "$approver_id" '{
  wait_timer: 0,
  prevent_self_review: false,
  reviewers: [{type: "User", id: $id}],
  deployment_branch_policy: {protected_branches: false, custom_branch_policies: true}
}')"
if [[ $DRY_RUN == 1 ]] && ! api GET /environments/production >/dev/null 2>&1; then
	echo "DRY-RUN: would allow tags v*.*.* to deploy to production"
elif api GET /environments/production/deployment-branch-policies \
	--jq '.branch_policies[] | select(.type == "tag" and .name == "v*.*.*") | .id' | grep -q .; then
	echo "tag policy v*.*.* exists"
else
	api_json POST /environments/production/deployment-branch-policies '{"name": "v*.*.*", "type": "tag"}'
fi

say "Rulesets"
existing=$(api GET /rulesets --jq '.[] | "\(.id)\t\(.name)"')
for file in "$RULESET_DIR"/*.json; do
	body=$(cat "$file")
	if [[ $REQUIRE_SIGNED_COMMITS == 1 ]] && [[ $(jq -r .target <<<"$body") == branch ]]; then
		body=$(jq '.rules += [{"type": "required_signatures"}]' <<<"$body")
	fi
	name=$(jq -r .name <<<"$body")
	id=$(awk -F'\t' -v n="$name" '$2 == n { print $1 }' <<<"$existing")
	if [[ -n $id ]]; then
		echo "updating ruleset '$name' ($id)"
		api_json PUT "/rulesets/$id" "$body"
	else
		echo "creating ruleset '$name'"
		api_json POST /rulesets "$body"
	fi
done

say "Done"
cat <<EOF
  development: push to develop (CI runs on every push)
  production:  open a PR develop → main; it merges once every required check passes
  release:     tag vX.Y.Z on main, then approve the 'production' deployment in Actions

Account-level steps this script can't do for you:
  - enable two-factor authentication: https://github.com/settings/security
  - optional: commit signing (git config commit.gpgsign true), then re-run with
    REQUIRE_SIGNED_COMMITS=1
EOF

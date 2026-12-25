# The `brew` branch

This branch is the fork's branch `ci-e2e-minimega` plus the changes that the
CherryMountain Brewery range needs from phēnix. To list them:

```bash
git log --reverse --oneline origin/ci-e2e-minimega..brew
```

Only the commits that change this file belong to this branch alone. They make the
image and the Compose file use the `brew` branches of the forks of the apps and
of minimega. The other commits can go upstream. To list the ones that cannot:

```bash
git log --reverse --oneline origin/ci-e2e-minimega..brew -- .github/BREW_BRANCH.md
```

## Move the branch forward

No automation moves this branch.

1. Rebase it. Git drops a commit that `ci-e2e-minimega` took unchanged. If it
   took another version of a change, use `git rebase --skip` for it.

   ```bash
   git fetch origin && git rebase origin/ci-e2e-minimega brew
   ```

2. Push the `brew` branches of the apps and of minimega first, and wait for the
   image of minimega, because the image of phēnix takes both. If minimega
   moved, write its new commit to [minimega.ref](e2e/minimega.ref). The E2E
   tests build that minimega, and the images of the range get their guest agent
   (`miniccc`) from it.

3. Run the tests and the hooks:

   ```bash
   make test
   prek run --from-ref origin/ci-e2e-minimega --to-ref HEAD
   ```

4. Push this branch with `git push --force-with-lease origin brew`.

The workflow [packages.yml](workflows/packages.yml) then publishes the image
`ghcr.io/<owner of the fork>/sceptre-phenix/phenix`, for amd64 and arm64, with
the tags `brew` and `sha-<short commit>`. A push that changes only docs
publishes nothing. When only the apps or minimega changed, start the workflow on
this branch with **Run workflow** in the **Actions** tab. That moves both tags to
a new image, so pin an image by its digest:

```bash
docker buildx imagetools inspect ghcr.io/<owner of the fork>/sceptre-phenix/phenix:brew
```

No other workflow runs on a push to this branch. Start **CI**, **Frontend**, and
**Lint** by hand, and **minimega E2E** to test this phēnix with real VMs. The
E2E tests take the apps that [companions.env](e2e/companions.env) names and the
minimega of `minimega.ref`, both from the `brew` branches.

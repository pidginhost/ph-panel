import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Badge } from "@phpanel/ui/components/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@phpanel/ui/components/alert-dialog";
import { GitBranch, Trash2, Plus, RefreshCw, Rocket } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";
import { gitRepositories as gitApi, type GitRepository } from "../../lib/api/account";

// The clone URL records creation input, not the current remote on the server.
function usesGitProtocol(cloneURL: string): boolean {
  return cloneURL.toLowerCase().startsWith("git://");
}

export function GitPage() {
  const { t } = useTranslation();
  const [repos, setRepos] = useState<GitRepository[]>([]);
  const [name, setName] = useState("");
  const [repoPath, setRepoPath] = useState("");
  const [cloneURL, setCloneURL] = useState("");
  const [branch, setBranch] = useState("");
  const [deployPath, setDeployPath] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [busy, setBusy] = useState<Record<string, "pull" | "deploy" | "delete">>({});
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [deployTarget, setDeployTarget] = useState<GitRepository | null>(null);
  const [deployTo, setDeployTo] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<GitRepository | null>(null);

  function load() {
    setLoading(true);
    setLoadError("");
    gitApi
      .list()
      .then((r) => setRepos(r.data || []))
      .catch((e: unknown) => setLoadError(e instanceof Error && e.message ? e.message : t("errors.git_list_failed")))
      .finally(() => setLoading(false));
  }
  useEffect(load, []);

  async function handleCreate(e: React.FormEvent) {
    e.preventDefault();
    if (!name.trim() || !repoPath.trim()) return;
    setSubmitting(true);
    try {
      const r = await gitApi.create({
        name: name.trim(),
        repo_path: repoPath.trim(),
        clone_url: cloneURL.trim() || undefined,
        branch: branch.trim() || undefined,
        deploy_path: deployPath.trim() || undefined,
      });
      const created = r.data;
      if (created) setRepos((prev) => [...prev, created]);
      setName(""); setRepoPath(""); setCloneURL(""); setBranch(""); setDeployPath("");
      toast.success(t("git.created"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("git.createFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  async function handlePull(repo: GitRepository) {
    setBusy((b) => ({ ...b, [repo.id]: "pull" }));
    try {
      const r = await gitApi.pull(repo.id);
      const updated = r.data;
      if (updated) setRepos((prev) => prev.map((x) => (x.id === repo.id ? updated : x)));
      toast.success(t("git.pulled"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("git.pullFailed"));
    } finally {
      setBusy((b) => { const n = { ...b }; delete n[repo.id]; return n; });
    }
  }

  function openDeploy(repo: GitRepository) {
    setDeployTo("");
    setDeployTarget(repo);
  }

  // A repository created without a deploy path gets one here; the server saves it.
  async function handleDeploy() {
    const repo = deployTarget;
    if (!repo) return;
    setBusy((b) => ({ ...b, [repo.id]: "deploy" }));
    try {
      const r = await gitApi.deploy(repo.id, repo.deploy_path ? {} : { deploy_path: deployTo.trim() });
      const updated = r.data;
      if (updated) setRepos((prev) => prev.map((x) => (x.id === repo.id ? updated : x)));
      toast.success(t("git.deployed"));
      setDeployTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("git.deployFailed"));
    } finally {
      setBusy((b) => { const n = { ...b }; delete n[repo.id]; return n; });
    }
  }

  async function handleDelete(repo: GitRepository) {
    setBusy((b) => ({ ...b, [repo.id]: "delete" }));
    try {
      await gitApi.delete(repo.id);
      setRepos((prev) => prev.filter((x) => x.id !== repo.id));
      toast.success(t("git.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("git.deleteFailed"));
    } finally {
      setBusy((b) => { const n = { ...b }; delete n[repo.id]; return n; });
    }
  }

  const deploying = !!deployTarget && busy[deployTarget.id] === "deploy";
  const deleting = !!deleteTarget && busy[deleteTarget.id] === "delete";

  return (
    <div className="space-y-6">
      <div>
        <h2 className="text-2xl font-bold">{t("git.title")}</h2>
        <p className="text-sm text-muted-foreground">
          {t("git.subtitle")}
        </p>
      </div>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("git.create")}</CardTitle>
          <CardDescription>
            {t("git.createHint")}
          </CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleCreate} className="flex items-end flex-wrap gap-2">
            <div className="space-y-1">
              <Label htmlFor="git-name" className="text-xs">{t("git.name")}</Label>
              <Input id="git-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="my-site" className="w-40" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="git-repo-path" className="text-xs">{t("git.repoPath")}</Label>
              <Input id="git-repo-path" value={repoPath} onChange={(e) => setRepoPath(e.target.value)} placeholder="repositories/my-site" className="w-56" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="git-clone-url" className="text-xs">{t("git.cloneURL")}</Label>
              <Input id="git-clone-url" value={cloneURL} onChange={(e) => setCloneURL(e.target.value)} placeholder="https://github.com/you/repo.git" className="w-72" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="git-branch" className="text-xs">{t("git.branch")}</Label>
              <Input id="git-branch" value={branch} onChange={(e) => setBranch(e.target.value)} placeholder="main" className="w-32" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="git-deploy-path" className="text-xs">{t("git.deployPath")}</Label>
              <Input id="git-deploy-path" value={deployPath} onChange={(e) => setDeployPath(e.target.value)} placeholder="public_html" className="w-48" />
            </div>
            <Button size="sm" type="submit" disabled={submitting || !name.trim() || !repoPath.trim()}>
              <Plus className="h-3.5 w-3.5 mr-1" />
              {submitting ? (cloneURL.trim() ? t("git.cloning") : t("git.creating")) : t("common.create")}
            </Button>
          </form>
        </CardContent>
      </Card>

      {loadError ? (
        <ErrorBanner message={loadError} onRetry={load} />
      ) : loading ? (
        <PageLoader />
      ) : repos.length === 0 ? (
        <EmptyState icon={GitBranch} title={t("git.emptyTitle")} description={t("git.emptyDescription")} />
      ) : (
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("git.name")}</TableHead>
            <TableHead>{t("git.colPath")}</TableHead>
            <TableHead>{t("git.colBranch")}</TableHead>
            <TableHead>{t("git.lastCommit")}</TableHead>
            <TableHead className="w-64">{t("common.actions")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {repos.map((repo) => (
            <TableRow key={repo.id}>
              <TableCell className="font-medium">{repo.name}</TableCell>
              <TableCell className="font-mono text-xs">
                {repo.repo_path}
                {usesGitProtocol(repo.clone_url) && (
                  <Badge variant="secondary" className="ml-2 font-sans">
                    {t("git.legacyClone")}
                  </Badge>
                )}
                {repo.deploy_path && (
                  <div className="font-sans text-muted-foreground">{t("git.deploysTo", { path: repo.deploy_path })}</div>
                )}
              </TableCell>
              <TableCell>{repo.default_branch ? <Badge variant="secondary">{repo.default_branch}</Badge> : NO_VALUE}</TableCell>
              <TableCell className="text-xs text-muted-foreground max-w-xs truncate">
                {repo.last_commit ? `${repo.last_commit} ${repo.last_commit_message}` : NO_VALUE}
              </TableCell>
              <TableCell className="space-x-1">
                <Button size="sm" variant="outline" disabled={!!busy[repo.id]} onClick={() => void handlePull(repo)}>
                  <RefreshCw className="h-3.5 w-3.5 mr-1" />{t("git.pull")}
                </Button>
                <Button size="sm" variant="outline" disabled={!!busy[repo.id]} onClick={() => openDeploy(repo)}>
                  <Rocket className="h-3.5 w-3.5 mr-1" />{t("git.deploy")}
                </Button>
                {/* One dialog per row: closing it returns focus to this row's trigger. */}
                <AlertDialog
                  open={deleteTarget?.id === repo.id}
                  onOpenChange={(open) => {
                    if (open) setDeleteTarget(repo);
                    else if (!deleting) setDeleteTarget(null);
                  }}
                >
                  <AlertDialogTrigger asChild>
                    <IconButton tooltip={t("common.delete")} disabled={!!busy[repo.id]}>
                      <Trash2 className="h-3.5 w-3.5" />
                    </IconButton>
                  </AlertDialogTrigger>
                  <AlertDialogContent size="sm">
                    <AlertDialogHeader>
                      <AlertDialogTitle>{t("git.deleteTitle", { name: repo.name })}</AlertDialogTitle>
                      <AlertDialogDescription>{t("git.deleteDescription")}</AlertDialogDescription>
                    </AlertDialogHeader>
                    <AlertDialogFooter>
                      <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
                      <AlertDialogAction
                        variant="destructive"
                        disabled={deleting}
                        onClick={(e) => {
                          // Stay open until the request ends, so a failure is not lost behind a closed dialog.
                          e.preventDefault();
                          void handleDelete(repo);
                        }}
                      >
                        {deleting ? t("git.deleting") : t("common.delete")}
                      </AlertDialogAction>
                    </AlertDialogFooter>
                  </AlertDialogContent>
                </AlertDialog>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      )}

      <AlertDialog open={!!deployTarget} onOpenChange={(open) => !open && !deploying && setDeployTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("git.deployTitle", { name: deployTarget?.name })}</AlertDialogTitle>
            <AlertDialogDescription>
              {deployTarget?.deploy_path
                ? t("git.deployDescription", { path: deployTarget.deploy_path })
                : t("git.deployPathNeeded")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          {deployTarget && !deployTarget.deploy_path && (
            <div className="space-y-1">
              <Label htmlFor="git-deploy-to">{t("git.deployTo")}</Label>
              <Input id="git-deploy-to" value={deployTo} onChange={(e) => setDeployTo(e.target.value)} placeholder="public_html" />
            </div>
          )}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deploying}>{t("common.cancel")}</AlertDialogCancel>
            <Button
              onClick={() => void handleDeploy()}
              disabled={deploying || (!deployTarget?.deploy_path && !deployTo.trim())}
            >
              {deploying ? t("git.deploying") : t("git.deploy")}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

/**
 * NodeFormPage service defaults.
 *
 * The panel refuses a node service template whose protocol the app cannot
 * serve from a stored connection. The form must not prefill a value the API
 * always rejects.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";

const api = vi.hoisted(() => ({
  get: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  createService: vi.fn(),
  listLabels: vi.fn(),
  getNodeConfig: vi.fn(),
  putNodeConfig: vi.fn(),
  push: vi.fn(),
  updateLabels: vi.fn(),
  runBootstrap: vi.fn(),
  retryProvision: vi.fn(),
  installCommand: vi.fn(),
  preflight: vi.fn(),
  initNodeRepo: vi.fn(),
  deleteService: vi.fn(),
  issueBootstrapToken: vi.fn(),
}));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({
  nodes: {
    installer: async () => ({ data: { static: true } }),
    get: api.get, create: api.create, update: api.update, createService: api.createService,
    push: api.push, updateLabels: api.updateLabels, runBootstrap: api.runBootstrap,
    retryProvision: api.retryProvision, installCommand: api.installCommand, preflight: api.preflight,
    deleteService: api.deleteService, issueBootstrapToken: api.issueBootstrapToken,
  },
  runtimes: { listLabels: api.listLabels },
  backups: { getNodeConfig: api.getNodeConfig, putNodeConfig: api.putNodeConfig, initNodeRepo: api.initNodeRepo },
}));
vi.mock("sonner", () => ({ toast }));

// The card loads its own data; NodeDNSClusterCard.test.tsx covers it.
vi.mock("../../components/NodeDNSClusterCard", () => ({
  NodeDNSClusterCard: ({ nodeId }: { nodeId: string }) => <div>DNS cluster card for {nodeId}</div>,
}));
// NodeIPPoolCard.test.tsx covers the pool card.
vi.mock("../../components/NodeIPPoolCard", () => ({
  NodeIPPoolCard: ({ nodeId }: { nodeId: string }) => <div>IP pool card for {nodeId}</div>,
}));

import { NodeFormPage } from "./NodeFormPage";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

// The engine select sits next to the service type select once "Database" is
// chosen; it shows the engine name.
function engineSelect(): HTMLElement {
  const engine = screen
    .getAllByRole("combobox")
    .find((el) => el.textContent === "MariaDB" || el.textContent === "PostgreSQL");
  if (!engine) throw new Error("engine select not found");
  return engine;
}

function renderNodeForm() {
  render(
    <TooltipProvider>
      <MemoryRouter initialEntries={["/nodes/node-1"]}>
        <Link to="/nodes/node-2">Second node</Link>
        <Link to="/nodes/new">New node</Link>
        <Routes>
          <Route path="/nodes/new" element={<NodeFormPage />} />
          <Route path="/nodes/:id" element={<NodeFormPage />} />
        </Routes>
      </MemoryRouter>
    </TooltipProvider>,
  );
}

function backupCard() {
  const card = screen.getByText("Backup config").closest<HTMLElement>('[data-slot="card"]');
  if (!card) throw new Error("backup card not found");
  return within(card);
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

describe("NodeFormPage service form", () => {
  beforeEach(() => {
    api.get.mockReset();
    api.createService.mockReset();
    api.listLabels.mockReset();
    api.getNodeConfig.mockReset();
    api.get.mockResolvedValue({
      data: {
        node: { id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active" },
        services: [],
      },
    });
    api.createService.mockResolvedValue({ data: { id: "svc-1" } });
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockRejectedValue(new Error("no config"));
  });

  it("shows the DNS cluster card only for an existing DNS-enabled node", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({
      data: {
        node: { id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active", dns_enabled: true },
        services: [],
      },
    });
    renderNodeForm();

    expect(await screen.findByText("DNS cluster card for node-1")).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "New node" }));
    await waitFor(() => expect(screen.queryByText(/DNS cluster card for/)).not.toBeInTheDocument());
  });

  it("shows the dedicated IP pool only for an existing node", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    expect(await screen.findByText(/IP pool card for/)).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "New node" }));
    await waitFor(() => expect(screen.queryByText(/IP pool card for/)).not.toBeInTheDocument());
  });

  it("shows no DNS cluster card for a node with DNS off", async () => {
    renderNodeForm();

    expect(await screen.findByDisplayValue("web-1")).toBeInTheDocument();
    expect(screen.queryByText(/DNS cluster card for/)).not.toBeInTheDocument();
  });

  it("prefills a file manager protocol the panel accepts", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    await waitFor(() => expect(api.get).toHaveBeenCalledWith("node-1"));
    await user.click(await screen.findByRole("button", { name: /add service/i }));

    expect(screen.getByDisplayValue("ftp")).toBeInTheDocument();
    expect(screen.getByDisplayValue("21")).toBeInTheDocument();

    const [, submit] = screen.getAllByRole("button", { name: /add service/i });
    await user.click(submit);

    await waitFor(() => expect(api.createService).toHaveBeenCalled());
    expect(api.createService.mock.calls[0][1]).toMatchObject({
      service_type: "file_manager",
      protocol: "ftp",
      port: 21,
    });
  });
  // The panel stores a database template's protocol as the db-manager
  // driver, and accepts only "mysql" and "postgresql".
  it("switches the database protocol and port with the engine", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    await waitFor(() => expect(api.get).toHaveBeenCalledWith("node-1"));
    await user.click(await screen.findByRole("button", { name: /add service/i }));

    const serviceType = screen.getAllByRole("combobox").find((el) => el.textContent === "File manager");
    if (!serviceType) throw new Error("service type select not found");
    await user.click(serviceType);
    await user.click(await screen.findByRole("option", { name: "Database" }));
    expect(screen.getByDisplayValue("mysql")).toBeInTheDocument();
    expect(screen.getByDisplayValue("3306")).toBeInTheDocument();

    await user.click(engineSelect());
    await user.click(await screen.findByRole("option", { name: "PostgreSQL" }));
    expect(screen.getByDisplayValue("postgresql")).toBeInTheDocument();
    expect(screen.getByDisplayValue("5432")).toBeInTheDocument();

    await user.click(engineSelect());
    await user.click(await screen.findByRole("option", { name: "MariaDB" }));
    expect(screen.getByDisplayValue("mysql")).toBeInTheDocument();
    expect(screen.getByDisplayValue("3306")).toBeInTheDocument();

    await user.click(engineSelect());
    await user.click(await screen.findByRole("option", { name: "PostgreSQL" }));
    const [, submit] = screen.getAllByRole("button", { name: /add service/i });
    await user.click(submit);
    await waitFor(() => expect(api.createService).toHaveBeenCalled());
    expect(api.createService.mock.calls[0][1]).toMatchObject({
      service_type: "database",
      engine: "postgresql",
      protocol: "postgresql",
      port: 5432,
    });
  });
});

// Saving sends the whole form, so a save before the loads finish would write
// the form's defaults over the node: a blank address and agent URL, and
// backups turned off.
describe("NodeFormPage load gating", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "disabled",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9443", notes: "rack 4",
    dns_enabled: true, mail_enabled: true,
    apps_enabled: true, redis_enabled: true, postgresql_enabled: true, mysql_enabled: true,
  };
  const otherNode = {
    ...node, id: "node-2", name: "web-2", hostname: "web-2.example.test",
    ip_address: "192.0.2.20", agent_url: "https://192.0.2.20:9443", notes: "rack 5",
  };
  const config = {
    node_id: node.id, enabled: true, s3_endpoint: "https://s3.example.test",
    s3_bucket: "backups", s3_region: "eu-west-1", repo_url: "s3:example.test/first",
    s3_access_key_set: false, s3_secret_key_set: false, passphrase_set: false,
    retention_daily_days: 14, retention_weekly_days: 56, retention_monthly_days: 180,
  };
  const otherConfig = { ...config, node_id: otherNode.id, repo_url: "s3:example.test/second" };

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.update.mockResolvedValue({ data: node });
    api.putNodeConfig.mockResolvedValue({ data: {} });
  });

  it("offers no save while the node is loading or failed to load", async () => {
    const user = userEvent.setup();
    let fail!: (err: Error) => void;
    api.get.mockReturnValueOnce(new Promise((_, reject) => { fail = reject; }));
    api.getNodeConfig.mockResolvedValue({ data: { enabled: true } });
    renderNodeForm();

    await waitFor(() => expect(api.get).toHaveBeenCalledWith("node-1"));
    expect(screen.queryByRole("button", { name: /update node|save/i })).not.toBeInTheDocument();

    await act(async () => { fail(new Error("Request failed (HTTP 502)")); });
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the node: Request failed (HTTP 502)");
    expect(screen.queryByRole("button", { name: /update node|save/i })).not.toBeInTheDocument();

    api.get.mockResolvedValueOnce({ data: { node, services: [] } });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByDisplayValue("192.0.2.10")).toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: "Update node" }));

    await waitFor(() => expect(api.update).toHaveBeenCalled());
    expect(api.update.mock.calls[0][1]).toMatchObject({
      ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9443", notes: "rack 4",
      status: "disabled", dns_enabled: true, mail_enabled: true,
      apps_enabled: true, redis_enabled: true, postgresql_enabled: true, mysql_enabled: true,
    });
  });

  it("shows a failed backup config load instead of a form of defaults", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { node, services: [] } });
    api.getNodeConfig.mockRejectedValueOnce(new Error("load_failed"));
    renderNodeForm();

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the backup config: load_failed");
    expect(screen.queryByText("Backups enabled for this node")).not.toBeInTheDocument();

    api.getNodeConfig.mockResolvedValueOnce({
      data: { enabled: true, repo_url: "s3:example.test/bucket", retention_daily_days: 7, retention_weekly_days: 28, retention_monthly_days: 90 },
    });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByDisplayValue("s3:example.test/bucket")).toBeInTheDocument());

    await user.click(backupCard().getByRole("button", { name: "Save" }));
    await waitFor(() => expect(api.putNodeConfig).toHaveBeenCalled());
    expect(api.putNodeConfig.mock.calls[0][1]).toMatchObject({ enabled: true, repo_url: "s3:example.test/bucket" });
  });

  it("keeps backup actions hidden until their load finishes without blocking node edits", async () => {
    const user = userEvent.setup();
    const pending = deferred<{ data: typeof config }>();
    api.get.mockResolvedValue({ data: { node, services: [] } });
    api.getNodeConfig.mockReturnValue(pending.promise);
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Update node" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith(node.id, expect.objectContaining({
      agent_url: node.agent_url, ip_address: node.ip_address,
    })));
    expect(backupCard().queryByRole("button")).not.toBeInTheDocument();
    expect(backupCard().queryByRole("switch")).not.toBeInTheDocument();
    expect(api.putNodeConfig).not.toHaveBeenCalled();

    await act(async () => { pending.resolve({ data: config }); });
    expect(await screen.findByDisplayValue(config.repo_url)).toBeInTheDocument();
    await user.click(backupCard().getByRole("button", { name: "Save" }));
    await waitFor(() => expect(api.putNodeConfig).toHaveBeenCalledWith(node.id, {
      enabled: true, s3_endpoint: config.s3_endpoint, s3_bucket: config.s3_bucket,
      s3_region: config.s3_region, repo_url: config.repo_url,
      s3_access_key: "", s3_secret_key: "", repo_passphrase: "",
      retention_daily_days: 14, retention_weekly_days: 56, retention_monthly_days: 180,
    }));
  });

  it("starts a new node with empty fields after editing an existing node", async () => {
    const user = userEvent.setup();
    api.get.mockImplementation((id: string) => Promise.resolve({
      data: { node: id === node.id ? node : otherNode, services: [] },
    }));
    api.getNodeConfig.mockResolvedValue({ data: config });
    api.create.mockResolvedValue({ data: otherNode });
    renderNodeForm();

    expect(await screen.findByDisplayValue(node.agent_url)).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "New node" }));
    expect(await screen.findByRole("heading", { name: "Create node" })).toBeInTheDocument();
    expect(screen.getByLabelText("Agent URL")).toHaveValue("");
    expect(api.get).toHaveBeenCalledTimes(1);

    await user.type(screen.getByLabelText("Agent URL"), "https://192.0.2.30:9443");
    await user.click(screen.getByRole("button", { name: "Create node" }));
    await waitFor(() => expect(api.create).toHaveBeenCalledWith({
      name: "", hostname: "", ip_address: "", notes: "", agent_url: "https://192.0.2.30:9443", agent_token: undefined,
      dns_enabled: false, mail_enabled: false, apps_enabled: false,
      redis_enabled: false, postgresql_enabled: false, mysql_enabled: false,
      node_type: "hosting", ipv6_address: "",
    }));
  });

  it("discards service drafts while a different node loads and retries", async () => {
    const user = userEvent.setup();
    const pending = deferred<{ data: { node: typeof otherNode; services: [] } }>();
    api.get.mockResolvedValueOnce({ data: { node, services: [] } }).mockReturnValueOnce(pending.promise);
    api.getNodeConfig.mockResolvedValue({ data: config });
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Add service" }));
    await user.type(screen.getByPlaceholderText(node.hostname), "draft.example.test");
    await user.click(screen.getByRole("link", { name: "Second node" }));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(otherNode.id));
    expect(screen.queryByRole("button", { name: /update node|save/i })).not.toBeInTheDocument();

    await act(async () => { pending.reject(new Error("node_unavailable")); });
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the node: node_unavailable");
    expect(screen.queryByRole("button", { name: /update node|save/i })).not.toBeInTheDocument();
    api.get.mockResolvedValueOnce({ data: { node: otherNode, services: [] } });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByDisplayValue(otherNode.agent_url)).toBeInTheDocument();
    expect(screen.queryByDisplayValue("draft.example.test")).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Add service" })).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Add service" }));
    expect(screen.getByPlaceholderText(otherNode.hostname)).toHaveValue("");

    await user.click(screen.getByRole("button", { name: "Update node" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith(otherNode.id, expect.objectContaining({
      name: otherNode.name, hostname: otherNode.hostname, agent_url: otherNode.agent_url,
      ip_address: otherNode.ip_address, notes: otherNode.notes,
    })));
  });

  it("does not replace another node's backup form when an earlier save finishes", async () => {
    const user = userEvent.setup();
    const pending = deferred<{ data: typeof config }>();
    api.get.mockImplementation((id: string) => Promise.resolve({
      data: { node: id === node.id ? node : otherNode, services: [] },
    }));
    api.getNodeConfig.mockImplementation((id: string) => Promise.resolve({
      data: id === node.id ? config : otherConfig,
    }));
    api.putNodeConfig.mockReturnValueOnce(pending.promise);
    renderNodeForm();

    expect(await screen.findByDisplayValue(config.repo_url)).toBeInTheDocument();
    await user.click(backupCard().getByRole("button", { name: "Save" }));
    await waitFor(() => expect(api.putNodeConfig).toHaveBeenCalledWith(node.id, expect.objectContaining({
      repo_url: config.repo_url,
    })));
    await user.click(screen.getByRole("link", { name: "Second node" }));
    expect(await screen.findByDisplayValue(otherConfig.repo_url)).toBeInTheDocument();
    expect(backupCard().getByRole("button", { name: "Save" })).toBeEnabled();

    await act(async () => { pending.resolve({ data: config }); });
    expect(screen.getByDisplayValue(otherConfig.repo_url)).toBeInTheDocument();
    expect(screen.queryByDisplayValue(config.repo_url)).not.toBeInTheDocument();
    await user.click(backupCard().getByRole("button", { name: "Save" }));
    await waitFor(() => expect(api.putNodeConfig).toHaveBeenLastCalledWith(otherNode.id, expect.objectContaining({
      repo_url: otherConfig.repo_url,
    })));
  });

  it.each(["success", "failure"])("ignores late load %s after switching nodes", async (outcome) => {
    const user = userEvent.setup();
    const pendingNode = deferred<{ data: { node: typeof node; services: [] } }>();
    const pendingBackup = deferred<{ data: typeof config }>();
    api.get.mockReturnValueOnce(pendingNode.promise).mockResolvedValue({ data: { node: otherNode, services: [] } });
    api.getNodeConfig.mockReturnValueOnce(pendingBackup.promise).mockResolvedValue({ data: otherConfig });
    renderNodeForm();

    await waitFor(() => expect(api.getNodeConfig).toHaveBeenCalledWith(node.id));
    await user.click(screen.getByRole("link", { name: "Second node" }));
    expect(await screen.findByDisplayValue(otherConfig.repo_url)).toBeInTheDocument();
    await act(async () => {
      if (outcome === "success") {
        pendingNode.resolve({ data: { node, services: [] } });
        pendingBackup.resolve({ data: config });
      } else {
        pendingNode.reject(new Error("node_unavailable"));
        pendingBackup.reject(new Error("backup_unavailable"));
      }
    });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByDisplayValue(otherNode.agent_url)).toBeInTheDocument();
    expect(screen.getByDisplayValue(otherConfig.repo_url)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update node" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith(otherNode.id, expect.objectContaining({
      agent_url: otherNode.agent_url, ip_address: otherNode.ip_address,
    })));
  });
});

describe("NodeFormPage node type and IPv6", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9443", notes: "",
    dns_enabled: true, node_type: "hosting", ipv6_address: "2001:db8::10",
  };

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockResolvedValue({ data: { enabled: false } });
    api.get.mockResolvedValue({ data: { node, services: [] } });
  });

  const otherServices = [
    "nodeForm.mailEnabled", "nodeForm.appsEnabled", "nodeForm.mysqlEnabled",
    "nodeForm.postgresqlEnabled", "nodeForm.redisEnabled",
  ];
  const noOtherService = {
    mail_enabled: false, apps_enabled: false, mysql_enabled: false,
    postgresql_enabled: false, redis_enabled: false,
  };

  it("offers static when supported and keeps only DNS of the services", async () => {
    const user = userEvent.setup();
    api.update.mockResolvedValue({ data: node });
    renderNodeForm();
    await user.click(await screen.findByRole("combobox", { name: "Node type" }));
    await user.click(await screen.findByRole("option", { name: "Static" }));
    expect(screen.getByRole("switch", { name: /DNS server/ })).toBeChecked();
    for (const key of otherServices) expect(screen.queryByText(i18n.t(key))).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update node" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith(node.id, expect.objectContaining({
      node_type: "static", dns_enabled: true, ...noOtherService,
    })));
  });

  it("shows only the DNS switch of a static node and saves its value", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { node: { ...node, node_type: "static", dns_enabled: false, mail_enabled: true }, services: [] } });
    api.update.mockResolvedValue({ data: node });
    renderNodeForm();

    const dns = await screen.findByRole("switch", { name: /DNS server/ });
    expect(dns).not.toBeChecked();
    for (const key of otherServices) expect(screen.queryByText(i18n.t(key))).not.toBeInTheDocument();
    await user.click(dns);
    await user.click(screen.getByRole("button", { name: "Update node" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith(node.id, expect.objectContaining({
      node_type: "static", dns_enabled: true, ...noOtherService,
    })));
  });

  it("offers no DNS switch for a new static node", async () => {
    const user = userEvent.setup();
    api.create.mockResolvedValue({ data: { id: "node-3" } });
    renderNodeForm();
    await screen.findByRole("switch", { name: /DNS server/ });
    await user.click(screen.getByRole("link", { name: "New node" }));
    // Switched on as a hosting node, then changed to static.
    await user.click(await screen.findByRole("switch", { name: /DNS server/ }));
    await user.click(screen.getByRole("combobox", { name: "Node type" }));
    await user.click(await screen.findByRole("option", { name: "Static" }));
    expect(screen.queryByRole("switch", { name: /DNS server/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create node" }));
    await waitFor(() => expect(api.create).toHaveBeenCalledWith(expect.objectContaining({
      node_type: "static", dns_enabled: false, ...noOtherService,
    })));
  });

  it("sends the chosen type and IPv6 address", async () => {
    const user = userEvent.setup();
    api.update.mockResolvedValue({ data: node });
    renderNodeForm();

    const ipv6 = await screen.findByLabelText("IPv6 address");
    expect(ipv6).toHaveValue("2001:db8::10");
    await user.clear(ipv6);
    await user.type(ipv6, "2001:db8::20");
    await user.click(screen.getByRole("combobox", { name: "Node type" }));
    await user.click(await screen.findByRole("option", { name: "DNS only" }));
    await user.click(screen.getByRole("button", { name: "Update node" }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith(node.id, expect.objectContaining({
      node_type: "dns_only", ipv6_address: "2001:db8::20",
    })));
  });

  it("shows the server's reason when a node cannot become DNS only", async () => {
    const user = userEvent.setup();
    api.update.mockRejectedValue(new Error("node has accounts"));
    renderNodeForm();

    await user.click(await screen.findByRole("combobox", { name: "Node type" }));
    await user.click(await screen.findByRole("option", { name: "DNS only" }));
    await user.click(screen.getByRole("button", { name: "Update node" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not save the node: node has accounts");
  });
});

describe("NodeFormPage push config", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9090", notes: "",
  };

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockResolvedValue({ data: { enabled: false } });
    api.get.mockResolvedValue({ data: { node, services: [] } });
  });

  it("pushes through the API client and confirms", async () => {
    const user = userEvent.setup();
    api.push.mockResolvedValue({ data: { status: "pushed" } });
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Push config" }));

    await waitFor(() => expect(api.push).toHaveBeenCalledWith("node-1"));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Configuration pushed to the agent"));
  });

  it("shows the server's reason when the push fails", async () => {
    const user = userEvent.setup();
    api.push.mockRejectedValue(new Error("dial failed"));
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Push config" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not push the configuration: dial failed"));
    expect(toast.success).not.toHaveBeenCalled();
  });
});

// Bootstrap and provisioning change status, IP and agent URL on the server.
// Saving sends all three, so the form has to follow them.
describe("NodeFormPage server-side node changes", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "provisioning",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9090", notes: "",
  };
  const creating = {
    ...node, ip_address: "", agent_url: "", provider_id: "prov-1", provision_state: "creating",
  };
  const ready = {
    ...creating, status: "active", ip_address: "192.0.2.50", agent_url: "https://192.0.2.50:9090",
    provision_state: "ready",
  };
  const command = "curl -fsSL 'https://panel.example.test/api/install/agent.sh?token=t' | sudo bash";

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockResolvedValue({ data: { enabled: false } });
    api.update.mockResolvedValue({ data: node });
    api.installCommand.mockResolvedValue({ data: null });
    api.preflight.mockResolvedValue({ data: [] });
  });

  async function runBootstrap(user: ReturnType<typeof userEvent.setup>) {
    await user.type(screen.getByPlaceholderText("Paste the token issued in step 1"), "tok");
    await user.click(screen.getByRole("button", { name: "Run bootstrap" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Bootstrap complete"));
  }

  it("saves a bootstrapped node as active, not provisioning", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { node, services: [] } });
    api.runBootstrap.mockResolvedValue({ data: null });
    renderNodeForm();

    await screen.findByDisplayValue("web-1");
    await runBootstrap(user);
    await user.click(screen.getByRole("button", { name: "Update node" }));

    await waitFor(() => expect(api.update).toHaveBeenCalled());
    expect(api.update.mock.calls[0][1]).toMatchObject({ status: "active" });
  });

  it("keeps a status the operator picked before bootstrap finished", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { node, services: [] } });
    api.runBootstrap.mockResolvedValue({ data: null });
    renderNodeForm();

    await screen.findByDisplayValue("web-1");
    const status = screen.getAllByRole("combobox").find((el) => el.textContent === "Provisioning");
    if (!status) throw new Error("status select not found");
    await user.click(status);
    await user.click(await screen.findByRole("option", { name: "Disabled" }));
    await runBootstrap(user);
    await user.click(screen.getByRole("button", { name: "Update node" }));

    await waitFor(() => expect(api.update).toHaveBeenCalled());
    expect(api.update.mock.calls[0][1]).toMatchObject({ status: "disabled" });
  });

  it("saves the address and status the provisioner wrote", async () => {
    const user = userEvent.setup();
    api.get
      .mockResolvedValueOnce({ data: { node: creating, services: [] } })
      .mockResolvedValue({ data: { node: ready, services: [] } });
    renderNodeForm();

    expect(await screen.findByDisplayValue("192.0.2.50")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update node" }));

    await waitFor(() => expect(api.update).toHaveBeenCalled());
    expect(api.update.mock.calls[0][1]).toMatchObject({
      status: "active", ip_address: "192.0.2.50", agent_url: "https://192.0.2.50:9090",
    });
  });

  it("does not overwrite an unsaved edit with a polled value", async () => {
    const user = userEvent.setup();
    const poll = deferred<{ data: { node: typeof ready; services: [] } }>();
    api.get
      .mockResolvedValueOnce({ data: { node: { ...creating, ip_address: "192.0.2.1" }, services: [] } })
      .mockReturnValueOnce(poll.promise)
      .mockResolvedValue({ data: { node: ready, services: [] } });
    renderNodeForm();

    const ip = await screen.findByDisplayValue("192.0.2.1");
    await user.clear(ip);
    await user.type(ip, "198.51.100.7");
    await act(async () => { poll.resolve({ data: { node: ready, services: [] } }); });

    expect(await screen.findByDisplayValue("https://192.0.2.50:9090")).toBeInTheDocument();
    expect(ip).toHaveValue("198.51.100.7");
  });

  it("ignores a poll answer that was read before a save", async () => {
    const user = userEvent.setup();
    const before = { ...creating, ip_address: "192.0.2.1" };
    const poll = deferred<{ data: { node: typeof before; services: [] } }>();
    api.get
      .mockResolvedValueOnce({ data: { node: before, services: [] } })
      .mockReturnValueOnce(poll.promise)
      .mockResolvedValue({ data: { node: { ...before, ip_address: "198.51.100.7" }, services: [] } });
    renderNodeForm();

    const ip = await screen.findByDisplayValue("192.0.2.1");
    await user.clear(ip);
    await user.type(ip, "198.51.100.7");
    await user.click(screen.getByRole("button", { name: "Update node" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Node updated"));

    await act(async () => { poll.resolve({ data: { node: before, services: [] } }); });
    expect(ip).toHaveValue("198.51.100.7");
  });

  it("shows the new install command after a retry", async () => {
    const user = userEvent.setup();
    const failed = { ...creating, provision_state: "error", provision_error: "bootstrap timed out" };
    const retry = deferred<{ data: { node_id: string; install_url: string; install_command: string } }>();
    api.get.mockResolvedValue({ data: { node: failed, services: [] } });
    api.retryProvision.mockReturnValue(retry.promise);
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Retry with fresh token" }));
    // The server moves the node back into the run before it answers.
    api.get.mockResolvedValue({ data: { node: creating, services: [] } });
    api.installCommand.mockResolvedValue({ data: { node_id: "node-1", install_url: "", install_command: command } });
    await act(async () => { retry.resolve({ data: { node_id: "node-1", install_url: "", install_command: command } }); });

    expect(await screen.findByText(command)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText("bootstrap timed out")).not.toBeInTheDocument());
  });

  it("explains a retry refused because auto-provisioning is not set up", async () => {
    const user = userEvent.setup();
    const failed = { ...creating, provision_state: "error", provision_error: "bootstrap timed out" };
    api.get.mockResolvedValue({ data: { node: failed, services: [] } });
    api.retryProvision.mockRejectedValue(
      Object.assign(new Error("provisioner_not_configured"), { code: "provisioner_not_configured" }),
    );
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Retry with fresh token" }));

    expect(
      await screen.findByText("Auto-provisioning is not set up on this panel. Check the panel configuration."),
    ).toBeInTheDocument();
  });
});

describe("NodeFormPage labels and services", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9090", notes: "",
  };

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockResolvedValue({ data: { enabled: false } });
    api.get.mockResolvedValue({ data: { node, services: [] } });
  });

  function labelsCard() {
    const card = screen.getByText("Labels").closest<HTMLElement>('[data-slot="card"]');
    if (!card) throw new Error("labels card not found");
    return within(card);
  }

  it("saves a label that was typed but not added", async () => {
    const user = userEvent.setup();
    api.updateLabels.mockResolvedValue({ data: { id: "node-1", labels: ["gpu"] } });
    renderNodeForm();

    const input = await screen.findByPlaceholderText("Type a label and press Enter");
    await user.type(input, "GPU");
    await user.click(labelsCard().getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api.updateLabels).toHaveBeenCalledWith("node-1", ["gpu"]));
    expect(await labelsCard().findByRole("button", { name: "Remove gpu" })).toBeInTheDocument();
    expect(input).toHaveValue("");
  });

  it("shows the list the server stored", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { node: { ...node, labels: ["ssd", "gpu"] }, services: [] } });
    api.updateLabels.mockResolvedValue({ data: { id: "node-1", labels: ["gpu", "ssd"] } });
    renderNodeForm();

    await screen.findByPlaceholderText("Type a label and press Enter");
    await user.click(labelsCard().getByRole("button", { name: "Save" }));

    await waitFor(() => expect(toast.success).toHaveBeenCalled());
    expect(labelsCard().getAllByRole("button", { name: /^Remove / }).map((b) => b.getAttribute("aria-label")))
      .toEqual(["Remove gpu", "Remove ssd"]);
  });

  it("shows why the server refused a label change", async () => {
    const user = userEvent.setup();
    const reason = i18n.t("errors.node_label_runtime_in_use", { lng: "en" });
    expect(reason).toBe("Accounts on this node use a runtime that needs this label. Move them first.");
    expect(typeof i18n.getResource("ro", "translation", "errors.node_label_runtime_in_use")).toBe("string");
    api.get.mockResolvedValue({ data: { node: { ...node, labels: ["gpu"] }, services: [] } });
    api.updateLabels.mockRejectedValue(new Error(reason));
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Remove gpu" }));
    await user.click(labelsCard().getByRole("button", { name: "Save" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(`Could not save the labels: ${reason}`));
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("shows the server's reason when a service is refused", async () => {
    const user = userEvent.setup();
    api.createService.mockRejectedValue(new Error("host: required"));
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Add service" }));
    const [, submit] = screen.getAllByRole("button", { name: "Add service" });
    await user.click(submit);

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not save the service: host: required"));
    expect(submit).toBeEnabled();
  });

  it("locks the protocol, which the service type decides", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Add service" }));

    expect(screen.getByDisplayValue("ftp")).toHaveAttribute("readonly");
  });

  it("adds a service once while the request is in flight", async () => {
    const user = userEvent.setup();
    const pending = deferred<{ data: { id: string } }>();
    api.createService.mockReturnValue(pending.promise);
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Add service" }));
    const [, submit] = screen.getAllByRole("button", { name: "Add service" });
    await user.click(submit);

    await waitFor(() => expect(submit).toBeDisabled());
    expect(submit).toHaveTextContent("Saving...");
    await user.click(submit);
    expect(api.createService).toHaveBeenCalledTimes(1);

    await act(async () => { pending.resolve({ data: { id: "svc-1" } }); });
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Service added"));
  });
});

describe("NodeFormPage fields", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9090", notes: "rack 4",
  };

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockResolvedValue({ data: { enabled: true, repo_url: "s3:example.test/bucket" } });
    api.get.mockResolvedValue({ data: { node, services: [] } });
  });

  it("ties every label to its field", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    expect(await screen.findByLabelText("Agent URL")).toHaveValue(node.agent_url);
    expect(screen.getByLabelText("Name")).toHaveValue("web-1");
    expect(screen.getByLabelText("Hostname")).toHaveValue(node.hostname);
    expect(screen.getByLabelText("IP address")).toHaveValue(node.ip_address);
    expect(screen.getByLabelText("Status")).toHaveRole("combobox");
    expect(screen.getByLabelText("Notes")).toHaveValue("rack 4");
    expect(screen.getByLabelText("Labels")).toHaveValue("");
    expect(screen.getByLabelText("Token")).toHaveValue("");

    expect(await screen.findByLabelText("Restic repo URL")).toHaveValue("s3:example.test/bucket");
    expect(screen.getByLabelText("Backups enabled for this node")).toHaveRole("switch");
    for (const name of [
      "S3 endpoint", "Bucket", "Region", "S3 access key", "S3 secret key",
      "Restic passphrase (auto-generated if blank)", "Keep daily snapshots (days)",
      "Keep weekly snapshots (days)", "Keep monthly snapshots (days)",
    ]) {
      expect(screen.getByLabelText(name)).toBeInTheDocument();
    }

    await user.click(screen.getByRole("button", { name: "Add service" }));
    expect(screen.getByLabelText("Service type")).toHaveRole("combobox");
    expect(screen.getByLabelText("Protocol")).toHaveValue("ftp");
    expect(screen.getByLabelText("Host")).toHaveValue("");
    expect(screen.getByLabelText("Port")).toHaveValue(21);
    expect(screen.getByLabelText("Root path")).toHaveValue("");
    expect(screen.getByLabelText("Default")).toHaveRole("switch");
  });

  it("announces a failed bootstrap", async () => {
    const user = userEvent.setup();
    api.runBootstrap.mockRejectedValue(new Error("dial tcp: connection refused"));
    renderNodeForm();

    await user.type(await screen.findByLabelText("Token"), "tok");
    await user.click(screen.getByRole("button", { name: "Run bootstrap" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("dial tcp: connection refused");
  });

  it("shows the agent port the panel uses and no agent token field", async () => {
    renderNodeForm();

    const url = await screen.findByLabelText("Agent URL");
    expect(url).toHaveAttribute("placeholder", "https://node1.example.com:9090");
    expect(screen.getByText(/Clearing it disconnects the node/)).toBeInTheDocument();
    expect(screen.queryByText("Agent token")).not.toBeInTheDocument();
  });

  it("asks for name, hostname and IP address when creating a node", async () => {
    const user = userEvent.setup();
    api.create.mockResolvedValue({ data: { ...node, id: "node-9" } });
    render(
      <TooltipProvider>
        <MemoryRouter initialEntries={["/nodes/new"]}>
          <Routes>
            <Route path="/nodes/new" element={<NodeFormPage />} />
            <Route path="/nodes/:id" element={<div>created</div>} />
          </Routes>
        </MemoryRouter>
      </TooltipProvider>,
    );

    expect(screen.queryByPlaceholderText("Auto-detected from agent")).not.toBeInTheDocument();
    expect(screen.getByText(/Leave empty to use the IP address below with port 9090/)).toBeInTheDocument();
    expect(screen.queryByLabelText("Status")).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Name"), "web-9");
    await user.type(screen.getByLabelText("Hostname"), "web-9.example.test");
    await user.type(screen.getByLabelText("IP address"), "192.0.2.90");
    await user.click(screen.getByRole("button", { name: "Create node" }));

    await waitFor(() => expect(api.create).toHaveBeenCalledWith(expect.objectContaining({
      name: "web-9", hostname: "web-9.example.test", ip_address: "192.0.2.90", agent_url: "",
    })));
    expect(api.create.mock.calls[0][0]).not.toHaveProperty("agent_token");
    expect(await screen.findByText("created")).toBeInTheDocument();
  });
});

describe("NodeFormPage service removal and backup form", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "active",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9090", notes: "",
  };
  const service = {
    id: "svc-1", node_id: "node-1", service_type: "database", engine: "mariadb",
    protocol: "mysql", host: "web-1.example.test", port: 3306, is_default: true,
  };
  const config = {
    node_id: node.id, enabled: true, s3_endpoint: "https://s3.example.test",
    s3_bucket: "backups", s3_region: "eu-west-1", repo_url: "s3:example.test/first",
    s3_access_key_set: true, s3_secret_key_set: true, passphrase_set: true,
    retention_daily_days: 7, retention_weekly_days: 28, retention_monthly_days: 90,
  };

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.listLabels.mockResolvedValue({ data: [] });
    api.getNodeConfig.mockResolvedValue({ data: config });
    api.putNodeConfig.mockResolvedValue({ data: config });
    api.get.mockResolvedValue({ data: { node, services: [service] } });
  });

  it("names the service in the removal dialog and leaves the node out of it", async () => {
    const user = userEvent.setup();
    api.deleteService.mockResolvedValue({ data: null });
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Delete" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("Remove the Database service?")).toBeInTheDocument();
    expect(within(dialog).getByText("Only this service entry is removed. The node itself is not deleted.")).toBeInTheDocument();
    expect(dialog).not.toHaveTextContent(/permanently deletes the node/i);

    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(api.deleteService).toHaveBeenCalledWith("node-1", "svc-1"));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Service removed"));
  });

  it("lets a retention value be cleared and retyped", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    const daily = await screen.findByLabelText("Keep daily snapshots (days)");
    await user.clear(daily);
    expect(daily).toHaveValue(null);
    await user.type(daily, "30");
    expect(daily).toHaveValue(30);

    await user.click(backupCard().getByRole("button", { name: "Save" }));
    await waitFor(() => expect(api.putNodeConfig).toHaveBeenCalledWith(node.id, expect.objectContaining({
      retention_daily_days: 30, retention_weekly_days: 28, retention_monthly_days: 90,
    })));
  });

  it("puts the minimum back when a retention field is left empty", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    const weekly = await screen.findByLabelText("Keep weekly snapshots (days)");
    await user.clear(weekly);
    await user.tab();

    expect(weekly).toHaveValue(1);
  });

  it("tests the connection only when the form matches the saved settings", async () => {
    const user = userEvent.setup();
    api.initNodeRepo.mockResolvedValue({ data: { success: true, already_initialised: true, message: "" } });
    renderNodeForm();

    const bucket = await screen.findByLabelText("Bucket");
    const test = backupCard().getByRole("button", { name: /Test connection/ });
    expect(test).toBeEnabled();
    expect(backupCard().queryByText(/Save first/)).not.toBeInTheDocument();

    await user.type(bucket, "-new");
    expect(test).toBeDisabled();
    expect(backupCard().getByText(
      "Save first. The test uses the saved settings and creates the repository if it does not exist.",
    )).toBeInTheDocument();
    await user.click(test);
    expect(api.initNodeRepo).not.toHaveBeenCalled();

    await user.click(backupCard().getByRole("button", { name: "Save" }));
    await waitFor(() => expect(test).toBeEnabled());
    expect(backupCard().queryByText(/Save first/)).not.toBeInTheDocument();
    await user.click(test);
    await waitFor(() => expect(api.initNodeRepo).toHaveBeenCalledWith(node.id));
  });
});

describe("NodeFormPage wording and dialogs", () => {
  const node = {
    id: "node-1", name: "web-1", hostname: "web-1.example.test", status: "provisioning",
    ip_address: "192.0.2.10", agent_url: "https://192.0.2.10:9090", notes: "", labels: ["gpu"],
    provider_id: "prov-1", provider_vm_id: "vm-123", provision_state: "cloud_init",
  };
  const service = {
    id: "svc-1", node_id: "node-1", service_type: "database", engine: "mariadb",
    protocol: "mysql", host: "web-1.example.test", port: 3306, is_default: true,
  };
  const config = {
    node_id: node.id, enabled: true, s3_endpoint: "https://s3.example.test",
    s3_bucket: "backups", s3_region: "eu-west-1", repo_url: "s3:example.test/first",
    s3_access_key_set: true, s3_secret_key_set: true, passphrase_set: false,
    retention_daily_days: 7, retention_weekly_days: 28, retention_monthly_days: 90,
  };
  const command = "curl -fsSL 'https://panel.example.test/api/install/agent.sh?token=t' | sudo bash";

  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.listLabels.mockResolvedValue({ data: ["ssd"] });
    api.getNodeConfig.mockResolvedValue({ data: config });
    api.get.mockResolvedValue({ data: { node, services: [service] } });
    api.installCommand.mockResolvedValue({ data: { node_id: node.id, install_url: "", install_command: command } });
    api.preflight.mockResolvedValue({ data: [{ name: "dns", status: "fail", detail: "no A record", hint: "add the A record" }] });
  });

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("names the provisioning steps and the copied command", async () => {
    const user = userEvent.setup();
    renderNodeForm();

    const steps = (await screen.findByText("Cloud init")).parentElement!.parentElement!;
    expect(steps).toHaveTextContent("PendingCreatingCloud initRegisteringReady");
    // The checks arrive with the first status poll, after the form itself.
    expect(await screen.findByText("Checks before bootstrap")).toBeInTheDocument();
    expect(screen.getByText("add the A record")).toBeInTheDocument();
    expect(screen.getByText("Provider VM ID:", { exact: false })).toHaveTextContent("vm-123");

    await user.click(await screen.findByRole("button", { name: "Copy install command" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Install command copied to clipboard"));
  });

  it("names the checks the server reports in the panel language and keeps a check it does not know", async () => {
    api.preflight.mockResolvedValue({
      data: [
        { name: "DNS A record", status: "ok", detail: "192.0.2.10" },
        { name: "Mail DNSBL", status: "warn", detail: "listed on 1 list" },
        { name: "SRS domain SPF", status: "warn", detail: "no SPF record on node.example.net" },
        { name: "Agent reachable", status: "pending" },
        { name: "Disk layout", status: "ok" },
      ],
    });
    await i18n.changeLanguage("ro");
    renderNodeForm();

    expect(await screen.findByText("Înregistrare DNS A")).toBeInTheDocument();
    expect(screen.getByText("Liste de blocare pentru mail (DNSBL)")).toBeInTheDocument();
    expect(screen.getByText("SPF pentru mailul redirecționat (SRS)")).toBeInTheDocument();
    expect(screen.getByText("Agent accesibil")).toBeInTheDocument();
    expect(screen.getByText("Disk layout")).toBeInTheDocument();
    expect(screen.queryByText("DNS A record")).not.toBeInTheDocument();
    expect(within(screen.getByText("Înregistrare DNS A").closest("li")!).getByText("Reușită")).toBeInTheDocument();
    expect(within(screen.getByText("Agent accesibil").closest("li")!).getByText("În curs")).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("says the result of each check in words, not only with an icon", async () => {
    api.preflight.mockResolvedValue({
      data: [
        { name: "DNS A record", status: "ok" },
        { name: "Mail DNSBL", status: "warn" },
        { name: "Reverse DNS", status: "fail" },
        { name: "Agent reachable", status: "pending" },
      ],
    });
    renderNodeForm();

    const check = async (name: string) => within((await screen.findByText(name)).closest("li")!);
    expect((await check("DNS A record")).getByText("Passed")).toBeInTheDocument();
    expect((await check("Mail blocklists (DNSBL)")).getByText("Warning")).toBeInTheDocument();
    expect((await check("Reverse DNS")).getByText("Failed")).toBeInTheDocument();
    expect((await check("Agent reachable")).getByText("Checking")).toBeInTheDocument();
  });

  it("offers a new token under its own name when the install command is gone", async () => {
    api.installCommand.mockResolvedValue({ data: null });
    renderNodeForm();

    expect(await screen.findByRole("button", { name: "Issue a new token" })).toBeInTheDocument();
    expect(screen.getByText(/The panel no longer has the install command/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry with fresh token" })).not.toBeInTheDocument();
  });

  it("marks a failed run with a translated badge and its own retry", async () => {
    api.get.mockResolvedValue({
      data: { node: { ...node, provision_state: "error", provision_error: "bootstrap timed out" }, services: [] },
    });
    renderNodeForm();

    expect(await screen.findByRole("button", { name: "Retry with fresh token" })).toBeInTheDocument();
    expect(screen.getAllByText("Error").some((el) => el.getAttribute("data-slot") === "badge")).toBe(true);
  });

  it("counts the minutes a bootstrap token lasts", async () => {
    const user = userEvent.setup();
    api.issueBootstrapToken.mockResolvedValue({
      data: { token: "tok", ca_fingerprint: "fp", install_snippet: "snippet", ttl_seconds: 60 },
    });
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Issue token" }));
    expect(await screen.findByText("Token expires in 1 minute.")).toBeInTheDocument();
  });

  it("names the service list actions and the unset credentials", async () => {
    renderNodeForm();

    expect(await screen.findByRole("columnheader", { name: "Actions" })).toBeInTheDocument();
    expect(await screen.findByLabelText(/S3 access key/)).toHaveAttribute("placeholder", "(unchanged)");
    expect(screen.getByLabelText(/Restic passphrase/)).toHaveAttribute("placeholder", "(generated on first save)");
    expect(screen.getByLabelText(/S3 secret key/)).toHaveAttribute("placeholder", "(unchanged)");
  });

  it("keeps the removal dialog open until the service is removed", async () => {
    const user = userEvent.setup();
    const pending = deferred<{ data: null }>();
    api.deleteService.mockReturnValue(pending.promise);
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("button", { name: "Removing..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    await act(async () => { pending.resolve({ data: null }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.deleteService).toHaveBeenCalledExactlyOnceWith("node-1", "svc-1");
  });

  it("keeps the removal dialog open when the removal fails", async () => {
    const user = userEvent.setup();
    api.deleteService.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    api.deleteService.mockResolvedValue({ data: null });
    renderNodeForm();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not remove the service: Request failed (HTTP 502)"));
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Service removed");
  });

  it("shows the whole form in Romanian", async () => {
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    renderNodeForm();

    expect(await screen.findByText("Provizionare automată")).toBeInTheDocument();
    expect(await screen.findByText("Comandă de instalare")).toBeInTheDocument();
    expect(await screen.findByText("Verificări înainte de bootstrap")).toBeInTheDocument();
    expect(screen.getByText("Etichete")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Eliminați gpu" })).toBeInTheDocument();
    expect(screen.getByPlaceholderText("Scrieți o etichetă și apăsați Enter")).toBeInTheDocument();
    expect(screen.getByText("Cunoscute:")).toBeInTheDocument();
    expect(await screen.findByText("Configurație backup")).toBeInTheDocument();
    expect(await screen.findByLabelText("Backup activat pentru acest nod")).toBeInTheDocument();
    expect(screen.getByLabelText(/Cheie de acces S3/)).toHaveAttribute("placeholder", "(neschimbată)");
    expect(screen.getByRole("button", { name: "Testați conexiunea (restic init)" })).toBeInTheDocument();
    expect(screen.getByText("Capabilitățile nodului")).toBeInTheDocument();
    expect(screen.getByText("Baze de date")).toBeInTheDocument();
    expect(screen.getByText("Bootstrap agent")).toBeInTheDocument();
    expect(screen.getByText("Pasul 1: emiteți tokenul")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Rulați bootstrap" })).toBeInTheDocument();
    expect(screen.getByLabelText("Adresă IP")).toHaveValue("192.0.2.10");
    expect(screen.getByRole("button", { name: "Trimiteți configurația" })).toBeInTheDocument();
    expect(screen.getAllByText("Salvată")).toHaveLength(2);
    expect(screen.getAllByRole("combobox").some((el) => el.textContent === "În curs de configurare")).toBe(true);
    expect(rawKeys()).toEqual([]);

    await user.click(screen.getByRole("button", { name: "Adăugați un serviciu" }));
    expect(screen.getAllByRole("combobox").some((el) => el.textContent === "Manager de fișiere")).toBe(true);
  });
});

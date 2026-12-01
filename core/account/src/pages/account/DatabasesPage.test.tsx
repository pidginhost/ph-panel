/**
 * DatabasesPage naming tests.
 *
 * Database and database-user names must start with the account prefix the
 * panel reports. The form shows the prefix as fixed text, the tenant types
 * the rest, and the page sends the full name. The API refuses anything
 * else, which the Go account API tests cover.
 */

import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { toast } from "sonner";

const api = vi.hoisted(() => ({
  dbList: vi.fn(),
  dbCreate: vi.fn(),
  dbNaming: vi.fn(),
  dbImport: vi.fn(),
  dbRotate: vi.fn(),
  dbDelete: vi.fn(),
  userList: vi.fn(),
  userCreate: vi.fn(),
  userDelete: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  databases: {
    list: api.dbList,
    create: api.dbCreate,
    naming: api.dbNaming,
    importDump: api.dbImport,
    rotatePassword: api.dbRotate,
    delete: api.dbDelete,
  },
  databaseUsers: {
    list: api.userList,
    create: api.userCreate,
    delete: api.userDelete,
  },
}));

const quota = vi.hoisted(() => ({ error: null as string | null }));

vi.mock("../../hooks/useQuota", () => ({
  useQuota: () => ({
    atLimit: () => false,
    remainingLabel: () => "",
    refresh: vi.fn(),
    error: quota.error,
  }),
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDate } from "@phpanel/core-shared/lib/format";
import { DatabasesPage } from "./DatabasesPage";

function renderPage() {
  return render(
    <TooltipProvider>
      <DatabasesPage />
    </TooltipProvider>,
  );
}

// Radix Select needs these to open in jsdom.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  vi.clearAllMocks();
  quota.error = null;
  // Non-empty lists keep the empty-state "Create" buttons off the page, so
  // the form's own submit button is the only one with that name.
  api.dbList.mockResolvedValue({
    data: [{ id: "db-0", account_id: "a-1", name: "alice_existing", engine: "mariadb", username: "alice_existing", created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z" }],
  });
  api.userList.mockResolvedValue({
    data: [{ id: "u-0", account_id: "a-1", engine: "mariadb", username: "alice_old", grants: [], created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z" }],
  });
  api.dbNaming.mockResolvedValue({ data: { prefix: "alice_" } });
});

describe("DatabasesPage dates", () => {
  it("formats the created date in the panel language, not the browser locale", async () => {
    const created = "2026-09-01T00:00:00Z";
    const english = formatDate(created);
    await i18n.changeLanguage("ro");
    try {
      renderPage();
      expect(formatDate(created)).not.toBe(english);
      expect(await screen.findByText(formatDate(created))).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("DatabasesPage naming", () => {
  it("prefixes the database and owner names with the account prefix", async () => {
    api.dbCreate.mockResolvedValue({
      data: {
        database: { id: "db-1", account_id: "a-1", name: "alice_blog", engine: "mariadb", username: "alice_blog_rw", created_at: "", updated_at: "" },
      },
    });
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /add database/i }));
    expect(screen.getAllByText("alice_")).toHaveLength(2);

    await userEvent.type(screen.getByLabelText(/database name/i), "blog");
    await userEvent.type(screen.getByLabelText(/^username$/i), "blog_rw");
    await userEvent.click(screen.getByRole("button", { name: /create database/i }));

    expect(api.dbCreate).toHaveBeenCalledWith({
      name: "alice_blog",
      engine: "mariadb",
      username: "alice_blog_rw",
      password: undefined,
    });
  });

  it("prefixes a standalone database user", async () => {
    api.userCreate.mockResolvedValue({
      data: {
        user: { id: "u-1", account_id: "a-1", engine: "mariadb", username: "alice_reader", created_at: "", updated_at: "" },
      },
    });
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /add user/i }));
    expect(screen.getByText("alice_")).toBeInTheDocument();

    await userEvent.type(screen.getByLabelText(/^username$/i), "reader");
    await userEvent.click(screen.getByRole("button", { name: /create user/i }));

    expect(api.userCreate).toHaveBeenCalledWith({
      engine: "mariadb",
      username: "alice_reader",
      password: undefined,
    });
  });

  it("does not offer to create names before the prefix is known", async () => {
    api.dbNaming.mockRejectedValue(new Error("naming unavailable"));
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /add database/i }));
    await userEvent.type(screen.getByLabelText(/database name/i), "blog");
    await userEvent.type(screen.getByLabelText(/^username$/i), "blog_rw");

    expect(screen.getByRole("button", { name: /create database/i })).toBeDisabled();
    expect(api.dbCreate).not.toHaveBeenCalled();
  });
});

describe("DatabasesPage loading", () => {
  it("says when the plan limits could not be read", async () => {
    quota.error = "Could not check your plan limits. Reload the page to try again.";
    renderPage();

    expect(await screen.findByText("Could not check your plan limits. Reload the page to try again.")).toBeInTheDocument();
  });

  it("shows the error with a retry instead of the empty states", async () => {
    api.dbList.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.queryByText("No databases yet")).not.toBeInTheDocument();
    expect(screen.queryByText("No database users yet")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("alice_old")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says why names cannot be created and lets the prefix be loaded again", async () => {
    api.dbNaming.mockRejectedValueOnce(new Error("naming unavailable"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: /add database/i }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("naming unavailable");
    await user.type(screen.getByLabelText(/database name/i), "blog");
    await user.type(screen.getByLabelText(/^username$/i), "blog_rw");
    expect(screen.getByRole("button", { name: /create database/i })).toBeDisabled();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByRole("button", { name: /create database/i })).toBeEnabled());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("DatabasesPage engines", () => {
  it("names the engines and offers MySQL and MariaDB as one choice", async () => {
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findAllByText("alice_existing"))[0].closest("tr")!;
    expect(within(row).getByText("MySQL / MariaDB")).toBeInTheDocument();
    expect(within(row).queryByText("mariadb")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /add database/i }));
    await user.click(screen.getByLabelText("Engine"));
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["MySQL / MariaDB", "PostgreSQL"]);
  });

  // cPanel imports are stored as "mysql"; the server links them with "mariadb" items.
  it("offers MySQL and MariaDB databases to a user of either engine", async () => {
    const stamp = { account_id: "a-1", created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z" };
    api.dbList.mockResolvedValue({
      data: [
        { ...stamp, id: "db-0", name: "alice_wp", engine: "mysql", username: "alice_wp" },
        { ...stamp, id: "db-1", name: "alice_shop", engine: "mariadb", username: "alice_shop" },
        { ...stamp, id: "db-2", name: "alice_stats", engine: "postgresql", username: "alice_stats" },
      ],
    });
    api.userList.mockResolvedValue({
      data: [
        { ...stamp, id: "u-0", engine: "mysql", username: "alice_old", grants: [] },
        { ...stamp, id: "u-1", engine: "mariadb", username: "alice_new", grants: [] },
      ],
    });
    const user = userEvent.setup();
    renderPage();

    for (const name of ["alice_old", "alice_new"]) {
      const row = (await screen.findByText(name)).closest("tr")!;
      await user.click(within(row).getByRole("button", { name: "Edit grants" }));
      const dialog = await screen.findByRole("alertdialog");
      expect(within(dialog).getByText("alice_wp")).toBeInTheDocument();
      expect(within(dialog).getByText("alice_shop")).toBeInTheDocument();
      expect(within(dialog).queryByText("alice_stats")).not.toBeInTheDocument();
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    }
  });

  it("creates MySQL items as mariadb whatever spelling the account already has", async () => {
    const stamp = { account_id: "a-1", created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z" };
    api.dbList.mockResolvedValue({
      data: [{ ...stamp, id: "db-0", name: "alice_wp", engine: "mysql", username: "alice_wp" }],
    });
    api.userList.mockResolvedValue({
      data: [{ ...stamp, id: "u-0", engine: "mysql", username: "alice_wp", grants: [] }],
    });
    api.userCreate.mockResolvedValue({ data: { user: { ...stamp, id: "u-1", engine: "mariadb", username: "alice_reader" } } });
    api.dbCreate.mockResolvedValue({
      data: { database: { ...stamp, id: "db-1", name: "alice_blog", engine: "mariadb", username: "alice_blog_rw" } },
    });
    const user = userEvent.setup();
    renderPage();
    await screen.findAllByText("alice_wp");

    await user.click(screen.getByRole("button", { name: /add user/i }));
    await user.type(screen.getByLabelText(/^username$/i), "reader");
    await user.click(screen.getByRole("button", { name: /create user/i }));
    await waitFor(() =>
      expect(api.userCreate).toHaveBeenCalledWith({ engine: "mariadb", username: "alice_reader", password: undefined }),
    );

    await user.click(screen.getByRole("button", { name: /add database/i }));
    await user.type(screen.getByLabelText(/database name/i), "blog");
    await user.type(screen.getByLabelText(/^username$/i), "blog_rw");
    await user.click(screen.getByRole("button", { name: /create database/i }));
    await waitFor(() =>
      expect(api.dbCreate).toHaveBeenCalledWith({
        name: "alice_blog", engine: "mariadb", username: "alice_blog_rw", password: undefined,
      }),
    );
  });
});

describe("DatabasesPage host", () => {
  const stamp = { account_id: "a-1", created_at: "2026-09-01T00:00:00Z", updated_at: "2026-09-01T00:00:00Z" };

  it("shows where to connect, with the port only when the server names one", async () => {
    api.dbList.mockResolvedValue({
      data: [
        { ...stamp, id: "db-0", name: "alice_wp", engine: "mariadb", username: "alice_wp_rw", host: "localhost" },
        { ...stamp, id: "db-1", name: "alice_stats", engine: "postgresql", username: "alice_stats_rw", host: "pg.example.test", port: 6432 },
        { ...stamp, id: "db-2", name: "alice_six", engine: "postgresql", username: "alice_six_rw", host: "2001:db8::5", port: 6432 },
      ],
    });
    renderPage();

    expect(await screen.findByRole("columnheader", { name: "Host" })).toBeInTheDocument();
    expect(within(screen.getByText("alice_wp").closest("tr")!).getByText("localhost")).toBeInTheDocument();
    expect(within(screen.getByText("alice_stats").closest("tr")!).getByText("pg.example.test:6432")).toBeInTheDocument();
    expect(within(screen.getByText("alice_six").closest("tr")!).getByText("[2001:db8::5]:6432")).toBeInTheDocument();
  });

  it("shows the host next to a new database's password", async () => {
    api.dbCreate.mockResolvedValue({
      data: {
        database: { ...stamp, id: "db-1", name: "alice_blog", engine: "postgresql", username: "alice_blog_rw", host: "pg.example.test", port: 6432 },
        password: "generated-secret",
      },
    });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: /add database/i }));
    await user.type(screen.getByLabelText(/database name/i), "blog");
    await user.type(screen.getByLabelText(/^username$/i), "blog_rw");
    await user.click(screen.getByRole("button", { name: /create database/i }));

    const dialog = await screen.findByRole("alertdialog", { name: "Password for alice_blog" });
    expect(dialog).toHaveTextContent("generated-secret");
    expect(within(dialog).getByText("pg.example.test:6432")).toBeInTheDocument();
  });

  it("shows the host next to a rotated password", async () => {
    api.dbList.mockResolvedValue({
      data: [{ ...stamp, id: "db-0", name: "alice_wp", engine: "mariadb", username: "alice_wp_rw", host: "localhost" }],
    });
    api.dbRotate.mockResolvedValue({ data: { password: "rotated-secret" } });
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("alice_wp")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Rotate password" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Rotate password" }));

    const dialog = await screen.findByRole("alertdialog", { name: "Password for alice_wp" });
    expect(within(dialog).getByText("localhost")).toBeInTheDocument();
  });
});

describe("DatabasesPage passwords", () => {
  it("labels the password fields and refuses a password under 8 characters", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: /add database/i }));
    await user.type(screen.getByLabelText(/database name/i), "blog");
    await user.type(screen.getByLabelText(/^username$/i), "blog_rw");
    await user.click(screen.getByLabelText(/generate a secure password/i));
    await user.type(screen.getByLabelText("Password"), "short");
    await user.type(screen.getByLabelText("Confirm password"), "short");
    await user.click(screen.getByRole("button", { name: /create database/i }));

    expect(toast.error).toHaveBeenCalledWith("Use a password of at least 8 characters.");
    expect(api.dbCreate).not.toHaveBeenCalled();
  });

  it("warns that sites using the old password stop working before a rotation", async () => {
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findAllByText("alice_existing"))[0].closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Rotate password" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(/stops working immediately/);
    expect(dialog).toHaveTextContent(/update them with the new password/);
    expect(api.dbRotate).not.toHaveBeenCalled();
  });
});

describe("DatabasesPage import", () => {
  async function pickFile(user: ReturnType<typeof userEvent.setup>, file: File) {
    const row = (await screen.findAllByText("alice_existing"))[0].closest("tr")!;
    await user.click(within(row).getByRole("button", { name: /import sql dump/i }));
    const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
    await user.upload(input, file);
    return row;
  }

  it("imports only after a confirmation that names the file and the database", async () => {
    let finish: (value: { data: { message: string } }) => void = () => {};
    api.dbImport.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();
    const file = new File(["select 1;"], "dump.sql", { type: "application/sql" });
    const row = await pickFile(user, file);

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Import dump.sql into alice_existing?");
    expect(api.dbImport).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Import" }));
    await waitFor(() => expect(api.dbImport).toHaveBeenCalledExactlyOnceWith("db-0", file));
    // The dialog stays open and busy until the import ends.
    expect(await within(dialog).findByRole("button", { name: "Importing..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    // The server's own English sentence is not what the customer reads.
    finish({ data: { message: "database import completed" } });
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Database import completed"));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(await within(row).findByRole("button", { name: /import sql dump/i })).toBeEnabled();
  });

  it("keeps the confirmation open with the same file when the import fails", async () => {
    api.dbImport.mockRejectedValueOnce(new Error("import down")).mockResolvedValue({ data: { message: "" } });
    const user = userEvent.setup();
    renderPage();
    const file = new File(["select 1;"], "dump.sql", { type: "application/sql" });
    await pickFile(user, file);

    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Import" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("import down"));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Import dump.sql into alice_existing?");

    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Import" }));
    await waitFor(() => expect(api.dbImport).toHaveBeenNthCalledWith(2, "db-0", file));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("does not import when the confirmation is cancelled", async () => {
    const user = userEvent.setup();
    renderPage();
    await pickFile(user, new File(["select 1;"], "dump.sql", { type: "application/sql" }));

    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.dbImport).not.toHaveBeenCalled();
  });

  it("refuses a file over the 64 MB limit before uploading it", async () => {
    const user = userEvent.setup();
    renderPage();
    const file = new File(["select 1;"], "huge.sql", { type: "application/sql" });
    Object.defineProperty(file, "size", { value: 64 * 1024 * 1024 + 1 });
    await pickFile(user, file);

    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith(
        "This file is larger than 64 MB. Split it into smaller files and import them one at a time.",
      ),
    );
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(api.dbImport).not.toHaveBeenCalled();
  });
});

describe("DatabasesPage delete", () => {
  it("keeps the database dialog open and busy until the delete ends", async () => {
    let finish: (value: object) => void = () => {};
    api.dbDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findAllByText("alice_existing"))[0].closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete database" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("alice_existing");
    await user.click(within(dialog).getByRole("button", { name: "Delete database" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.dbDelete).toHaveBeenCalledExactlyOnceWith("db-0");
  });

  it("keeps the databases and users on screen under the error when the refresh after a delete fails", async () => {
    api.dbDelete.mockResolvedValue({});
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findAllByText("alice_existing"))[0].closest("tr")!;
    api.dbList.mockRejectedValueOnce(new Error("Refresh failed"));
    await user.click(within(row).getByRole("button", { name: "Delete database" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete database" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getAllByText("alice_existing").length).toBeGreaterThan(0);
    expect(screen.getByText("alice_old")).toBeInTheDocument();
  });

  it("keeps the database dialog open for another try when the delete fails", async () => {
    api.dbDelete.mockRejectedValueOnce(new Error("delete down"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findAllByText("alice_existing"))[0].closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete database" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete database" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("delete down"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete database" })).toBeEnabled();
  });

  it("keeps the user dialog open and busy until the delete ends", async () => {
    let finish: (value: object) => void = () => {};
    api.userDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("alice_old")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete user" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete user" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.userDelete).toHaveBeenCalledExactlyOnceWith("u-0");
  });

  it("keeps the user dialog open for another try when the delete fails", async () => {
    api.userDelete.mockRejectedValueOnce(new Error("user delete down"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("alice_old")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete user" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete user" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("user delete down"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete user" })).toBeEnabled();
  });
});

describe("DatabasesPage refusals", () => {
  async function createBlog(user: ReturnType<typeof userEvent.setup>) {
    await user.click(await screen.findByRole("button", { name: "Add database" }));
    await user.type(screen.getByLabelText("Database name"), "blog");
    await user.type(screen.getByLabelText("Username"), "blog");
    await user.click(screen.getByRole("button", { name: "Create database" }));
  }

  it("says in words that a database name is already in use", async () => {
    api.dbCreate.mockRejectedValue(
      Object.assign(new Error("database_name_taken"), { code: "database_name_taken", status: 409 }),
    );
    const user = userEvent.setup();
    renderPage();
    await createBlog(user);

    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith("This database name is already in use. Choose another name."),
    );
  });

  it("never shows a bare error code", async () => {
    api.dbCreate.mockRejectedValue(
      Object.assign(new Error("database_create_failed"), { code: "database_create_failed", status: 500 }),
    );
    const user = userEvent.setup();
    renderPage();
    await createBlog(user);

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not create the database. Try again."));
  });

  it("says in words that a database username is already in use", async () => {
    api.userCreate.mockRejectedValue(
      Object.assign(new Error("database_user_taken"), { code: "database_user_taken", status: 409 }),
    );
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Add user" }));
    await user.type(screen.getByLabelText("Username"), "reader");
    await user.click(screen.getByRole("button", { name: "Create user" }));

    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith("This username is already in use. Choose another username."),
    );
  });

  it("has Romanian wording for every refusal the page words itself", () => {
    const codes = [
      "database_name_taken", "database_user_taken", "database_already_exists",
      "database_user_already_exists", "db_cluster_capacity_reached", "db_cluster_unavailable",
    ];
    for (const lng of ["en", "ro"]) {
      const bundle = i18n.getResourceBundle(lng, "translation") as Record<string, string>;
      for (const code of codes) {
        expect(bundle[`databases.error.${code}`], `${lng} ${code}`).toBeTruthy();
      }
    }
  });
});

describe("DatabasesPage language", () => {
  it("reads in Romanian with diacritics", async () => {
    await i18n.changeLanguage("ro");
    try {
      const user = userEvent.setup();
      renderPage();

      await screen.findAllByText("alice_existing");
      expect(screen.getByRole("button", { name: "Adăugați o bază de date" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Adăugați un utilizator" })).toBeInTheDocument();
      expect(screen.getByText("Bazele dumneavoastră de date")).toBeInTheDocument();
      expect(screen.getAllByRole("columnheader", { name: "Tip" })).toHaveLength(2);
      expect(screen.getAllByRole("button", { name: "Schimbați parola" })).toHaveLength(2);
      await user.click(screen.getByRole("button", { name: "Adăugați o bază de date" }));
      expect(screen.getByLabelText("Parolă sigură generată automat")).toBeChecked();
      expect(screen.getByRole("columnheader", { name: "Creată la" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
      await user.click(screen.getByRole("button", { name: "Ștergeți baza de date" }));
      expect(await screen.findByRole("alertdialog")).toHaveTextContent(
        'Baza de date "alice_existing" este ștearsă de pe server împreună cu utilizatorul ei și cu toate datele.',
      );
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("says in English that two typed passwords differ", async () => {
    const user = userEvent.setup();
    renderPage();

    await screen.findAllByText("alice_existing");
    await user.click(screen.getByRole("button", { name: "Add database" }));
    await user.type(screen.getByLabelText("Database name"), "blog");
    await user.type(screen.getByLabelText("Username"), "blog");
    await user.click(screen.getByLabelText("Generate a secure password for me"));
    await user.type(screen.getByLabelText("Password"), "longenough1");
    await user.type(screen.getByLabelText("Confirm password"), "different12");
    await i18n.changeLanguage("ro");
    try {
      await user.click(screen.getByRole("button", { name: "Creați baza de date" }));
      await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Parolele nu coincid"));
    } finally {
      await i18n.changeLanguage("en");
    }
    await user.click(screen.getByRole("button", { name: "Create database" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Passwords do not match"));
    expect(api.dbCreate).not.toHaveBeenCalled();
  });
});

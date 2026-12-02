import React from "react";
import { render, screen } from "@testing-library/react";
import { describe, expect, test, vi } from "vitest";
import userEvent from "@testing-library/user-event";
import RepositoryPicker, {
  conversationRepositoryOptions,
  repositoryChipLabel,
} from "../src/RepositoryPicker";

const repositories = [
  { id: "frontend", name: "frontend", projectId: "p" },
  { id: "backend", name: "backend", projectId: "p" },
  { id: "other", name: "other", projectId: "other" },
];

describe("conversation repository selection", () => {
  test("lists only project repositories and defaults to no pick", () => {
    const options = conversationRepositoryOptions(repositories, "p");
    expect(options.map((o) => o.value)).toEqual(["", "backend", "frontend"]);
    expect(options[0].label).toBe("不选择仓库（空白工作区）");
  });

  test("hides the picker when the project has fewer than two repositories", () => {
    const { container } = render(
      <RepositoryPicker
        chat={{
          projectId: "p",
          repositories: [{ id: "only", name: "only", projectId: "p" }],
          repositoryId: "",
          selectRepository: vi.fn(),
        }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  test("selects a repository from the menu", async () => {
    const select = vi.fn();
    render(
      <RepositoryPicker
        chat={{
          projectId: "p",
          repositories,
          repositoryId: "",
          repositoryPath: "",
          selectRepository: select,
        }}
      />,
    );
    const trigger = screen.getByRole("button", { name: /^仓库范围/ });
    trigger.getBoundingClientRect = () => ({
      top: 500,
      bottom: 528,
      left: 200,
      right: 450,
      width: 250,
      height: 28,
    });
    const user = userEvent.setup();
    await user.click(trigger);
    await user.click(screen.getByRole("option", { name: /^frontend/ }));
    expect(select).toHaveBeenCalledWith("frontend", "");
  });

  test("shows a locked chip once a workspace is bound", () => {
    render(
      <RepositoryPicker
        chat={{
          projectId: "p",
          repositories,
          repositoryId: "frontend",
          repositoryPath: "apps/web",
          repositoryLocked: true,
          selectRepository: vi.fn(),
        }}
      />,
    );
    expect(screen.getByText("frontend / apps/web")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^仓库范围/ })).not.toBeInTheDocument();
  });

  test("chip label includes the optional subfolder", () => {
    expect(repositoryChipLabel(repositories, "p", "frontend", "packages/api")).toBe(
      "frontend / packages/api",
    );
  });

  test("selection is unavailable while saving", () => {
    render(
      <RepositoryPicker
        chat={{
          projectId: "p",
          repositories,
          repositoryId: "",
          repositoryBusy: true,
          selectRepository: vi.fn(),
        }}
      />,
    );
    expect(screen.getByRole("button", { name: /^仓库范围/ })).toBeDisabled();
  });
});

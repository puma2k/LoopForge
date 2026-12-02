import React, { useEffect, useRef, useState } from "react";
import { SelectMenu } from "./ui";
import HarnessIcon from "./HarnessIcon";
import "./repository-picker.css";

export function conversationRepositoryOptions(repositories, projectId, selected = "") {
  const available = (repositories || [])
    .filter((r) => r.projectId === projectId)
    .sort((a, b) => (a.name || a.id).localeCompare(b.name || b.id, "zh"));
  const options = [
    { value: "", label: "不选择仓库（空白工作区）" },
    ...available.map((r) => ({ value: r.id, label: r.name || r.id })),
  ];
  if (selected && !available.some((r) => r.id === selected)) {
    options.push({
      value: selected,
      label: `仓库已不可用 · ${selected}`,
      disabled: true,
    });
  }
  return options;
}

export function repositoryChipLabel(repositories, projectId, repositoryId, repositoryPath) {
  if (!repositoryId) return "不选择仓库（空白工作区）";
  const options = conversationRepositoryOptions(repositories, projectId, repositoryId);
  const name = options.find((o) => o.value === repositoryId)?.label || repositoryId;
  const path = (repositoryPath || "").trim().replace(/^\/+|\/+$/g, "");
  return path ? `${name} / ${path}` : name;
}

export default function RepositoryPicker({ chat }) {
  const trigger = useRef(null);
  const pathRef = useRef(null);
  const [open, setOpen] = useState(false);
  const [pathDraft, setPathDraft] = useState(chat.repositoryPath || "");
  const locked = !!chat.repositoryLocked;
  const disabled = !!(
    chat.busy ||
    chat.repositoryBusy ||
    chat.readOnly ||
    locked
  );
  useEffect(() => {
    if (disabled) setOpen(false);
  }, [disabled]);
  useEffect(() => {
    setPathDraft(chat.repositoryPath || "");
  }, [chat.repositoryPath, chat.repositoryId]);
  const projectRepos = (chat.repositories || []).filter((r) => r.projectId === chat.projectId);
  if (!chat.projectId || projectRepos.length < 2) return null;
  if (locked) {
    const label = repositoryChipLabel(
      chat.repositories,
      chat.projectId,
      chat.repositoryId,
      chat.repositoryPath,
    );
    return (
      <span
        className="repository-context repository-fixed"
        title="工作区已绑定，仓库范围不可更改。请新建对话以选择其他仓库。"
      >
        <HarnessIcon name="lock" size={12} interactive={false} />
        <span>{label}</span>
      </span>
    );
  }
  const options = conversationRepositoryOptions(
    chat.repositories,
    chat.projectId,
    chat.repositoryId,
  );
  const label = repositoryChipLabel(
    chat.repositories,
    chat.projectId,
    chat.repositoryId,
    chat.repositoryPath,
  );
  const menuOptions = options
    .filter((o) => !o.disabled)
    .map((o) => ({
      id: o.value,
      label: o.label,
      description: o.value ? "平台会检出该仓库到对话工作区" : "空白可写目录，由 Agent 自行 clone",
      icon: o.value ? "git" : "folder",
    }));
  async function applyPath() {
    const next = pathDraft.trim().replace(/^\/+|\/+$/g, "");
    if (!chat.repositoryId) return;
    if (next === (chat.repositoryPath || "")) return;
    await chat.selectRepository(chat.repositoryId, next);
  }
  return (
    <span className="menu-anchor repository-context" title={label}>
      <button
        ref={trigger}
        type="button"
        className="context-pill repository-picker"
        aria-label={`仓库范围：${label}`}
        aria-haspopup="listbox"
        aria-expanded={open}
        disabled={disabled}
        onClick={() => setOpen(!open)}
      >
        <HarnessIcon name="git" size={13} interactive={false} />
        <span>{label}</span>
        <HarnessIcon name="chevron-down" size={12} interactive={false} />
      </button>
      <SelectMenu
        open={open}
        label="仓库"
        value={chat.repositoryId || ""}
        options={menuOptions}
        onSelect={(id) => {
          void chat.selectRepository(id, id ? pathDraft : "");
          if (!id) setPathDraft("");
        }}
        onClose={() => setOpen(false)}
        anchorRef={trigger}
        searchable
      />
      {chat.repositoryId ? (
        <label className="repository-path">
          <span className="sr-only">子目录</span>
          <input
            ref={pathRef}
            type="text"
            value={pathDraft}
            disabled={disabled}
            placeholder="可选子目录，例如 packages/api"
            aria-label="仓库子目录"
            onChange={(e) => setPathDraft(e.target.value)}
            onBlur={() => void applyPath()}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                e.currentTarget.blur();
              }
            }}
          />
        </label>
      ) : null}
    </span>
  );
}

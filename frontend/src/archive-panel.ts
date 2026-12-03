// Author: Santosh Tripathee
// Archive modal controller backed by archive.go bindings and native <dialog>.

import {
    CheckArchive,
    DeleteArchivedFilePermanently,
    GetArchivedFiles,
    GetArchiveSettings,
    RestoreArchivedFile,
} from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { Archive, X, createLucideIcon } from './icons';
import { setupInsightsPage } from './insights-page';
import { showConfirmDialog } from './ui-dialog';

import './archive-panel.css';

const bindingsAvailable = () => Boolean((window as { go?: unknown }).go);
const runtimeAvailable = () => Boolean((window as { runtime?: unknown }).runtime);

let navButton: HTMLButtonElement | null = null;
let modalEl: HTMLDialogElement | null = null;
let latestCheck: Date | null = null;

export function setupArchivePanel() {
    navButton = document.querySelector<HTMLButtonElement>('#archive-button');
    navButton?.addEventListener('click', () => { void openArchiveModal(); });
    // Sync Insights adds its sidebar button right under Archive, so start it from here
    setupInsightsPage();

    modalEl = document.createElement('dialog');
    modalEl.id = 'archive-dialog';
    modalEl.className = 'archive-dialog';
    modalEl.setAttribute('aria-labelledby', 'archive-panel-heading');
    modalEl.innerHTML = [
        '<div class="archive-panel-shell">',
        '<div class="archive-panel-title">',
        '<div class="archive-title-left">',
        '<span id="archive-dialog-icon" class="icon-slot-16 archive-title-icon"></span>',
        '<div><h2 id="archive-panel-heading">Archived files</h2><p id="archive-panel-subtitle"></p></div>',
        '</div>',
        '<button class="archive-close" id="archive-panel-close" type="button" aria-label="Close archive dialog"></button>',
        '</div>',
        '<div class="archive-summary">',
        '<div class="archive-tile"><p>Kept</p><p id="archive-kept-count">0 files</p></div>',
        '<div class="archive-tile"><p>Verified</p><p id="archive-verified-count" class="archive-good">0</p></div>',
        '<div class="archive-tile archive-check-tile">',
        '<div><p>Last check</p><p id="archive-last-check">Not yet</p></div>',
        '<button id="archive-check-button" type="button">Check now</button>',
        '</div>',
        '</div>',
        '<p id="archive-panel-status" role="status"></p>',
        '<div id="archive-list" class="archive-list"></div>',
        '</div>',
    ].join('');

    modalEl.querySelector('#archive-dialog-icon')?.appendChild(createLucideIcon(Archive, { size: 16 }));
    modalEl.querySelector('#archive-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(modalEl);

    document.getElementById('archive-panel-close')?.addEventListener('click', closeArchiveModal);
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void runArchiveCheck(); });

    modalEl.addEventListener('click', (ev) => {
        if (ev.target === modalEl) closeArchiveModal();
    });
    modalEl.addEventListener('close', () => {
        navButton?.focus();
    });

    if (runtimeAvailable()) {
        EventsOn('archive-change', () => {
            if (modalEl?.open) {
                void renderArchiveList();
            } else {
                void refreshArchiveCount();
            }
        });
    }

    if (bindingsAvailable()) {
        void refreshArchiveCount();
    }
}

async function openArchiveModal() {
    if (!modalEl) return;
    setArchiveStatus('', false);
    if (!modalEl.open) {
        modalEl.showModal();
    }
    document.getElementById('archive-panel-close')?.focus();
    await renderArchiveList();
}

function closeArchiveModal() {
    if (modalEl?.open) modalEl.close();
}

async function refreshArchiveCount() {
    try {
        const items = await GetArchivedFiles();
        updateNavBadge(items.length);
    } catch {
        // Optional when backend bindings are not mounted yet.
    }
}

function updateNavBadge(total: number) {
    if (!navButton) return;
    const iconWrap = document.createElement('span');
    iconWrap.className = 'nav-icon-slot';
    iconWrap.appendChild(createLucideIcon(Archive, { size: 16 }));

    const textWrap = document.createElement('span');
    textWrap.textContent = 'Archive';

    navButton.replaceChildren(iconWrap, textWrap);
    if (total > 0) {
        navButton.appendChild(buildTextNode('span', 'archive-count-badge', String(total)));
    }
}

function setArchiveStatus(msg: string, isErr: boolean) {
    const statusEl = document.getElementById('archive-panel-status');
    if (!statusEl) return;
    statusEl.textContent = msg;
    statusEl.classList.toggle('archive-status-error', isErr);
}

async function renderArchiveList() {
    const listEl = document.getElementById('archive-list');
    if (!listEl) return;

    if (!bindingsAvailable()) {
        updateNavBadge(0);
        writeLabel('archive-panel-subtitle', 'Deleted files stay here and can be restored any time.');
        writeLabel('archive-kept-count', '0 files');
        writeLabel('archive-verified-count', '0');
        writeLabel('archive-last-check', 'Not yet');
        renderEmptyPlaceholder(listEl);
        return;
    }

    let items: main.ArchivedFile[];
    let cfg: main.ArchiveSettings;
    try {
        [items, cfg] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (err) {
        listEl.textContent = `Cannot load the archive: ${err}`;
        return;
    }
    updateNavBadge(items.length);

    writeLabel('archive-panel-subtitle', cfg.autoDeleteDays === 'off'
        ? 'Deleted files stay here and can be restored any time.'
        : `Deleted files stay here for ${cfg.autoDeleteDays} days and can be restored any time.`);

    const verifiedTotal = items.filter(entry => entry.status === 'ok' && entry.matchesOriginal).length;
    writeLabel('archive-kept-count', `${items.length} ${items.length === 1 ? 'file' : 'files'}`);
    writeLabel('archive-verified-count', String(verifiedTotal));
    writeLabel('archive-last-check', latestCheck ? formatTimestamp(latestCheck) : 'Not yet');

    listEl.replaceChildren();
    if (items.length === 0) {
        renderEmptyPlaceholder(listEl);
        return;
    }
    for (const entry of items) {
        listEl.appendChild(buildArchiveRow(entry));
    }
}

function renderEmptyPlaceholder(container: HTMLElement) {
    const box = document.createElement('div');
    box.className = 'archive-empty';
    box.append(
        buildTextNode('p', 'archive-empty-title', 'Nothing in the archive'),
        buildTextNode('p', '', 'Archived files and folders appear here.'),
    );
    container.replaceChildren(box);
}

function buildArchiveRow(entry: main.ArchivedFile): HTMLElement {
    const row = document.createElement('div');
    row.className = 'archive-row';

    const isDir = entry.reason === 'folder deleted';
    const extTag = isDir
        ? 'DIR'
        : entry.fileName.includes('.') ? entry.fileName.split('.').pop()!.slice(0, 4).toUpperCase() : 'FILE';
    const chip = buildTextNode('div', 'archive-type', extTag);
    if (entry.status !== 'ok') chip.classList.add('archive-type-problem');

    const details = document.createElement('div');
    details.className = 'archive-details';

    const titleRow = document.createElement('div');
    titleRow.className = 'archive-name-line';
    titleRow.append(buildTextNode('span', 'archive-name', entry.fileName), buildStatusBadge(entry));

    const reasonText = isDir
        ? `Deleted folder · ${entry.originalPath}`
        : (entry.reason === 'deleted' || entry.reason === 'removed by user' ? 'Deleted' : 'Renamed or moved');
    const metaEl = buildTextNode('p', 'archive-meta', `${reasonText} · ${formatByteCount(entry.sizeBytes)} · ${formatTimestamp(new Date(entry.archivedAt))}`);
    const lockEl = buildTextNode('p', 'archive-lock', formatRetentionNotice(entry));
    if (entry.status !== 'ok') lockEl.classList.add('archive-lock-problem');
    details.append(titleRow, metaEl, lockEl);

    const restoreBtn = buildTextNode('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    restoreBtn.type = 'button';
    if (entry.status !== 'ok') {
        restoreBtn.disabled = true;
        restoreBtn.title = 'Copy changed or missing, so restore is blocked';
    }
    restoreBtn.addEventListener('click', () => { void handleRestore(entry, restoreBtn); });

    // Keep the delete action visible while the archive protects this copy.
    const deleteBtn = buildTextNode('button', 'archive-delete', 'Delete permanently') as HTMLButtonElement;
    deleteBtn.type = 'button';
    deleteBtn.disabled = !entry.canDeletePermanently;
    deleteBtn.title = lockEl.textContent ?? '';
    deleteBtn.addEventListener('click', () => { void handleDelete(entry, deleteBtn); });

    const btnGroup = document.createElement('div');
    btnGroup.className = 'archive-actions';
    btnGroup.append(restoreBtn, deleteBtn);

    row.append(chip, details, btnGroup);
    return row;
}

function buildStatusBadge(entry: main.ArchivedFile): HTMLElement {
    switch (entry.status) {
        case 'missing':
            return buildTextNode('span', 'archive-badge archive-badge-bad', 'Missing');
        case 'changed':
            return buildTextNode('span', 'archive-badge archive-badge-warn', 'Changed');
        default:
            if (entry.matchesOriginal) {
                return buildTextNode('span', 'archive-badge archive-badge-good', 'Verified');
            }
            const badge = buildTextNode('span', 'archive-badge archive-badge-info', 'Saved');
            badge.title = entry.reason === 'folder deleted' ? 'Saved from the workspace folder' : 'Saved from the last stored copy';
            return badge;
    }
}

// Show the retention date alongside any problem with the archived copy.
function formatRetentionNotice(entry: main.ArchivedFile): string {
    const notices: string[] = [];
    if (entry.status === 'missing') notices.push('Archived copy was removed outside FileSync');
    if (entry.status === 'changed') notices.push('Archived copy was changed outside FileSync, so restore is blocked');

    // Format the backend deadline in the device's local time.
    const deadline = new Date(entry.retainUntil);
    if (!entry.canDeletePermanently && !Number.isNaN(deadline.getTime())) {
        const date = deadline.toLocaleDateString([], { year: 'numeric', month: 'short', day: 'numeric' });
        notices.push(entry.autoDelete ? `Auto-delete scheduled for ${date}` : `Locked until ${date}`);
    } else if (!entry.canDeletePermanently) {
        notices.push('Locked');
    } else if (entry.autoDelete) {
        notices.push('Deletes automatically soon');
    }
    return notices.join(' · ') || 'Kept until deleted';
}

async function handleRestore(entry: main.ArchivedFile, btn: HTMLButtonElement) {
    btn.disabled = true;
    btn.textContent = 'Restoring…';
    try {
        const restoredAs = await RestoreArchivedFile(entry.id);
        setArchiveStatus(`Restored ${restoredAs} to Synced Files.`, false);
    } catch (err) {
        setArchiveStatus(`Couldn't restore ${entry.fileName}: ${err}`, true);
    }
    await renderArchiveList();
}

// Confirm the named archive copy before requesting permanent deletion.
async function handleDelete(entry: main.ArchivedFile, btn: HTMLButtonElement) {
    if (btn.disabled) return;

    // Explain the effect on the local archive before asking for confirmation.
    const description = entry.reason === 'folder deleted' ? 'This folder and its contents' : 'This file';
    const confirmed = await showConfirmDialog({
        title: 'Delete permanently?',
        message: `Remove “${entry.fileName}” from the archive on this device? ${description} can no longer be restored from this archive. Other devices keep their copies.`,
        confirmLabel: 'Delete permanently',
        variant: 'danger',
    });
    if (!confirmed) return;

    // Prevent repeat requests while the archive removes the copy.
    btn.disabled = true;
    btn.textContent = 'Deleting…';
    try {
        await DeleteArchivedFilePermanently(entry.id);
        setArchiveStatus(`Permanently deleted ${entry.fileName} from this device’s archive.`, false);
    } catch (err) {
        setArchiveStatus(`Couldn't delete ${entry.fileName}: ${err}`, true);
    }
    await renderArchiveList();
}

async function runArchiveCheck() {
    if (!bindingsAvailable()) return;
    const btn = document.querySelector<HTMLButtonElement>('#archive-check-button');
    if (btn) {
        btn.disabled = true;
        btn.textContent = 'Checking…';
    }
    try {
        const res = await CheckArchive();
        latestCheck = new Date();
        const issues = res.changed + res.missing;
        setArchiveStatus(
            issues === 0
                ? `Checked ${res.checked} ${res.checked === 1 ? 'file' : 'files'}. Everything matches.`
                : `Checked ${res.checked} files: ${res.changed} changed, ${res.missing} missing.`,
            issues > 0,
        );
    } catch (err) {
        setArchiveStatus(`Couldn't check the archive: ${err}`, true);
    } finally {
        if (btn) {
            btn.disabled = false;
            btn.textContent = 'Check now';
        }
    }
    await renderArchiveList();
}

function writeLabel(id: string, value: string) {
    const el = document.getElementById(id);
    if (el) el.textContent = value;
}

function formatByteCount(bytes: number): string {
    if (bytes < 1024) return `${bytes} bytes`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function formatTimestamp(dt: Date): string {
    return Number.isNaN(dt.getTime()) ? '' : dt.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

function buildTextNode(tag: string, className: string, content: string): HTMLElement {
    const el = document.createElement(tag);
    if (className) el.className = className;
    el.textContent = content;
    return el;
}

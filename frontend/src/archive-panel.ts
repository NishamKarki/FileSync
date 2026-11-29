// Author: Santosh Tripathee
// Archive panel using native HTML <dialog> and Lucide icons.
// Lists files that were deleted, renamed or moved out of Synced Files.
// Each row shows verification status, lock period, and Restore / Delete actions.
// The auto-delete choice is on the Settings page (settings-page.ts).
// The Go side is in archive.go.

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

import './archive-panel.css';

function hasGoBindings(): boolean {
    return Boolean((window as { go?: unknown }).go);
}

function hasWailsRuntime(): boolean {
    return Boolean((window as { runtime?: unknown }).runtime);
}

let archiveButton: HTMLButtonElement | null = null;
let archiveDialog: HTMLDialogElement | null = null;
let lastCheckTime: Date | null = null;

// Called once by main-window.ts, after the main window is on the screen
export function setupArchivePanel() {
    archiveButton = document.querySelector<HTMLButtonElement>('#archive-button');
    archiveButton?.addEventListener('click', () => { void openArchivePanel(); });

    archiveDialog = document.createElement('dialog');
    archiveDialog.id = 'archive-dialog';
    archiveDialog.className = 'archive-dialog';
    archiveDialog.setAttribute('aria-labelledby', 'archive-panel-heading');
    archiveDialog.innerHTML = `
        <div class="archive-panel-shell">
            <div class="archive-panel-title">
                <div class="archive-title-left">
                    <span id="archive-dialog-icon" class="icon-slot-16 archive-title-icon"></span>
                    <div>
                        <h2 id="archive-panel-heading">Archived files</h2>
                        <p id="archive-panel-subtitle"></p>
                    </div>
                </div>
                <button class="archive-close" id="archive-panel-close" type="button" aria-label="Close archive dialog"></button>
            </div>
            <div class="archive-summary">
                <div class="archive-tile"><p>Kept</p><p id="archive-kept-count">0 files</p></div>
                <div class="archive-tile"><p>Verified</p><p id="archive-verified-count" class="archive-good">0</p></div>
                <div class="archive-tile archive-check-tile">
                    <div><p>Last check</p><p id="archive-last-check">Not yet</p></div>
                    <button id="archive-check-button" type="button">Check now</button>
                </div>
            </div>
            <p id="archive-panel-status" role="status"></p>
            <div id="archive-list" class="archive-list"></div>
        </div>`;
    archiveDialog.querySelector('#archive-dialog-icon')?.appendChild(createLucideIcon(Archive, { size: 16 }));
    archiveDialog.querySelector('#archive-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(archiveDialog);

    document.getElementById('archive-panel-close')?.addEventListener('click', closeArchivePanel);
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void runArchiveCheck(); });

    archiveDialog.addEventListener('click', (clickEvent) => {
        if (clickEvent.target === archiveDialog) closeArchivePanel();
    });
    archiveDialog.addEventListener('close', () => {
        archiveButton?.focus();
    });

    if (hasWailsRuntime()) {
        EventsOn('archive-change', () => {
            if (archiveDialog?.open) {
                void renderArchiveList();
            } else {
                void refreshArchiveCount();
            }
        });
    }

    if (hasGoBindings()) {
        void refreshArchiveCount();
    }
}

async function openArchivePanel() {
    if (!archiveDialog) return;
    setArchiveStatus('', false);
    if (!archiveDialog.open) {
        archiveDialog.showModal();
    }
    document.getElementById('archive-panel-close')?.focus();
    await renderArchiveList();
}

function closeArchivePanel() {
    if (archiveDialog?.open) archiveDialog.close();
}

// Preserves the Lucide icon slot and renders an optional count badge
async function refreshArchiveCount() {
    try {
        const archivedFiles = await GetArchivedFiles();
        updateArchiveButton(archivedFiles.length);
    } catch {
        // Count badge is optional when backend is unavailable
    }
}

function updateArchiveButton(keptCount: number) {
    if (!archiveButton) return;
    const iconSlot = document.createElement('span');
    iconSlot.className = 'nav-icon-slot';
    iconSlot.appendChild(createLucideIcon(Archive, { size: 16 }));

    const label = document.createElement('span');
    label.textContent = 'Archive';

    archiveButton.replaceChildren(iconSlot, label);
    if (keptCount > 0) {
        const badge = document.createElement('span');
        badge.className = 'archive-count-badge';
        badge.textContent = String(keptCount);
        archiveButton.appendChild(badge);
    }
}

function setArchiveStatus(message: string, isError: boolean) {
    const status = document.getElementById('archive-panel-status');
    if (!status) return;
    status.textContent = message;
    status.classList.toggle('archive-status-error', isError);
}

// Loads the archive from Go and draws one row per file
async function renderArchiveList() {
    const archiveList = document.getElementById('archive-list');
    if (!archiveList) return;

    if (!hasGoBindings()) {
        updateArchiveButton(0);
        setText('archive-panel-subtitle', 'Deleted files stay here and can be restored any time.');
        setText('archive-kept-count', '0 files');
        setText('archive-verified-count', '0');
        setText('archive-last-check', 'Not yet');
        renderArchiveEmptyState(archiveList);
        return;
    }

    let archivedFiles: main.ArchivedFile[];
    let settings: main.ArchiveSettings;
    try {
        [archivedFiles, settings] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (loadError) {
        archiveList.textContent = `Cannot load the archive: ${loadError}`;
        return;
    }
    updateArchiveButton(archivedFiles.length);

    setText('archive-panel-subtitle', settings.autoDeleteDays === 'off'
        ? 'Deleted files stay here and can be restored any time.'
        : `Deleted files stay here for ${settings.autoDeleteDays} days and can be restored any time.`);

    const verifiedCount = archivedFiles.filter(file => file.status === 'ok' && file.matchesOriginal).length;
    setText('archive-kept-count', `${archivedFiles.length} ${archivedFiles.length === 1 ? 'file' : 'files'}`);
    setText('archive-verified-count', String(verifiedCount));
    setText('archive-last-check', lastCheckTime ? formatTime(lastCheckTime) : 'Not yet');

    archiveList.replaceChildren();
    if (archivedFiles.length === 0) {
        renderArchiveEmptyState(archiveList);
        return;
    }
    for (const archivedFile of archivedFiles) {
        archiveList.appendChild(buildArchiveRow(archivedFile));
    }
}

function renderArchiveEmptyState(archiveList: HTMLElement) {
    const emptyState = document.createElement('div');
    emptyState.className = 'archive-empty';
    emptyState.append(
        createTextElement('p', 'archive-empty-title', 'Nothing in the archive'),
        createTextElement('p', '', 'Archived files and folders appear here.'),
    );
    archiveList.replaceChildren(emptyState);
}

// One archived file: type chip, name and badge, details, lock line, buttons
function buildArchiveRow(archivedFile: main.ArchivedFile): HTMLElement {
    const row = document.createElement('div');
    row.className = 'archive-row';

    // Identify folder snapshots without changing the archive record format.
    const isFolder = archivedFile.reason === 'folder deleted';
    const extension = isFolder ? 'DIR' : archivedFile.fileName.includes('.') ? archivedFile.fileName.split('.').pop()!.slice(0, 4).toUpperCase() : 'FILE';
    const typeChip = createTextElement('div', 'archive-type', extension);
    if (archivedFile.status !== 'ok') typeChip.classList.add('archive-type-problem');

    const details = document.createElement('div');
    details.className = 'archive-details';
    const nameLine = document.createElement('div');
    nameLine.className = 'archive-name-line';
    nameLine.append(createTextElement('span', 'archive-name', archivedFile.fileName), buildBadge(archivedFile));

    const reason = isFolder ? `Deleted folder · ${archivedFile.originalPath}` :
        archivedFile.reason === 'deleted' || archivedFile.reason === 'removed by user' ? 'Deleted' : 'Renamed or moved';
    const metaLine = createTextElement('p', 'archive-meta',
        `${reason} · ${formatSize(archivedFile.sizeBytes)} · ${formatTime(new Date(archivedFile.archivedAt))}`);
    const lockLine = createTextElement('p', 'archive-lock', describeLock(archivedFile));
    if (archivedFile.status !== 'ok') lockLine.classList.add('archive-lock-problem');
    details.append(nameLine, metaLine, lockLine);

    const restoreButton = createTextElement('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    restoreButton.type = 'button';
    if (archivedFile.status !== 'ok') {
        restoreButton.disabled = true;
        restoreButton.title = 'Copy changed or missing, so restore is blocked';
    }
    restoreButton.addEventListener('click', () => { void restoreFile(archivedFile, restoreButton); });

    const deleteButton = createTextElement('button', 'archive-delete', archivedFile.canDeletePermanently ? 'Delete' : 'Locked') as HTMLButtonElement;
    deleteButton.type = 'button';
    if (!archivedFile.canDeletePermanently) {
        deleteButton.disabled = true;
        deleteButton.title = `Locked until ${new Date(archivedFile.retainUntil).toLocaleDateString()}`;
    }
    deleteButton.addEventListener('click', () => { void deleteFile(archivedFile, deleteButton); });

    const actions = document.createElement('div');
    actions.className = 'archive-actions';
    actions.append(restoreButton, deleteButton);

    row.append(typeChip, details, actions);
    return row;
}

function buildBadge(archivedFile: main.ArchivedFile): HTMLElement {
    if (archivedFile.status === 'missing') return createTextElement('span', 'archive-badge archive-badge-bad', 'Missing');
    if (archivedFile.status === 'changed') return createTextElement('span', 'archive-badge archive-badge-warn', 'Changed');
    if (archivedFile.matchesOriginal) return createTextElement('span', 'archive-badge archive-badge-good', 'Verified');
    const savedBadge = createTextElement('span', 'archive-badge archive-badge-info', 'Saved');
    savedBadge.title = archivedFile.reason === 'folder deleted' ? 'Saved from the workspace folder' : 'Saved from the last stored copy';
    return savedBadge;
}

function describeLock(archivedFile: main.ArchivedFile): string {
    if (archivedFile.status === 'missing') return 'Archived copy was removed outside FileSync';
    if (archivedFile.status === 'changed') return 'Archived copy was changed outside FileSync, so restore is blocked';
    const days = archivedFile.daysUntilUnlock;
    const dayText = `${days} ${days === 1 ? 'day' : 'days'}`;
    if (archivedFile.autoDelete) return days > 0 ? `Deletes automatically in ${dayText}` : 'Deletes automatically soon';
    return days > 0 ? `Permanent delete unlocks in ${dayText}` : 'Kept until deleted';
}

async function restoreFile(archivedFile: main.ArchivedFile, restoreButton: HTMLButtonElement) {
    restoreButton.disabled = true;
    restoreButton.textContent = 'Restoring…';
    try {
        const restoredName = await RestoreArchivedFile(archivedFile.id);
        setArchiveStatus(`Restored ${restoredName} to Synced Files.`, false);
    } catch (restoreError) {
        setArchiveStatus(`Couldn't restore ${archivedFile.fileName}: ${restoreError}`, true);
    }
    await renderArchiveList();
}

async function deleteFile(archivedFile: main.ArchivedFile, deleteButton: HTMLButtonElement) {
    if (deleteButton.dataset.confirming !== 'yes') {
        deleteButton.dataset.confirming = 'yes';
        deleteButton.textContent = 'Confirm delete';
        deleteButton.classList.add('archive-delete-confirm');
        return;
    }
    deleteButton.disabled = true;
    try {
        await DeleteArchivedFilePermanently(archivedFile.id);
        setArchiveStatus(`Deleted ${archivedFile.fileName} from the archive. Record kept.`, false);
    } catch (deleteError) {
        setArchiveStatus(`Couldn't delete ${archivedFile.fileName}: ${deleteError}`, true);
    }
    await renderArchiveList();
}

async function runArchiveCheck() {
    if (!hasGoBindings()) return;
    const checkButton = document.querySelector<HTMLButtonElement>('#archive-check-button');
    if (checkButton) {
        checkButton.disabled = true;
        checkButton.textContent = 'Checking…';
    }
    try {
        const summary = await CheckArchive();
        lastCheckTime = new Date();
        const problems = summary.changed + summary.missing;
        setArchiveStatus(problems === 0
            ? `Checked ${summary.checked} ${summary.checked === 1 ? 'file' : 'files'}. Everything matches.`
            : `Checked ${summary.checked} files: ${summary.changed} changed, ${summary.missing} missing.`, problems > 0);
    } catch (checkError) {
        setArchiveStatus(`Couldn't check the archive: ${checkError}`, true);
    } finally {
        if (checkButton) {
            checkButton.disabled = false;
            checkButton.textContent = 'Check now';
        }
    }
    await renderArchiveList();
}

function setText(elementID: string, text: string) {
    const element = document.getElementById(elementID);
    if (element) element.textContent = text;
}

function formatSize(sizeBytes: number): string {
    if (sizeBytes < 1024) return `${sizeBytes} bytes`;
    if (sizeBytes < 1024 * 1024) return `${(sizeBytes / 1024).toFixed(1)} KB`;
    return `${(sizeBytes / (1024 * 1024)).toFixed(1)} MB`;
}

function formatTime(time: Date): string {
    return Number.isNaN(time.getTime()) ? '' : time.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

function createTextElement(tagName: string, className: string, text: string): HTMLElement {
    const element = document.createElement(tagName);
    if (className) element.className = className;
    element.textContent = text;
    return element;
}

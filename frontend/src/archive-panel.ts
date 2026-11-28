// Author: Santosh Tripathee
// Archive panel and Settings window
// The Archive button opens a list of files that were deleted, renamed or
// moved out of Synced Files. Each one shows whether its copy is verified,
// how long it is locked, and buttons to restore or delete it.
// The Settings button opens a window to choose whether archived files are
// deleted automatically after 15, 30 or 45 days, or kept (Off).
// The Go side is in archive.go.

import {
    CheckArchive,
    DeleteArchivedFilePermanently,
    GetArchivedFiles,
    GetArchiveSettings,
    RestoreArchivedFile,
    SaveArchiveSettings,
} from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';

import './archive-panel.css';

// Settings dropdown choices. The values match archiveAutoDeleteChoices in archive.go.
const autoDeleteChoices = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

let archiveButton: HTMLButtonElement | null = null;
let settingsButton: HTMLButtonElement | null = null;
let archiveOverlay: HTMLDivElement | null = null;
let settingsOverlay: HTMLDivElement | null = null;
let lastCheckTime: Date | null = null;
let settingsStatusTimer: number | undefined;

// Called once by main-window.ts, after the main window is on the screen
export function setupArchivePanel() {
    archiveButton = document.querySelector<HTMLButtonElement>('#archive-button');
    settingsButton = document.querySelector<HTMLButtonElement>('#settings-button');
    archiveButton?.addEventListener('click', () => { void openArchivePanel(); });
    settingsButton?.addEventListener('click', () => { void openSettings(); });

    // Archive panel, hidden until the Archive button is clicked
    archiveOverlay = createOverlay(`
        <div class="archive-panel" role="dialog" aria-modal="true" aria-labelledby="archive-panel-heading">
            <div class="archive-panel-title">
                <div>
                    <h2 id="archive-panel-heading">Archived files</h2>
                    <p id="archive-panel-subtitle"></p>
                </div>
                <button class="archive-close" id="archive-panel-close" type="button" aria-label="Close">×</button>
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
            <div id="archive-list"></div>
        </div>`);
    document.getElementById('archive-panel-close')?.addEventListener('click', () => closeOverlay(archiveOverlay, archiveButton));
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void runArchiveCheck(); });

    // Settings window, hidden until the Settings button is clicked
    settingsOverlay = createOverlay(`
        <div class="archive-panel settings-panel" role="dialog" aria-modal="true" aria-labelledby="settings-heading">
            <div class="archive-panel-title">
                <h2 id="settings-heading">Settings</h2>
                <button class="archive-close" id="settings-close" type="button" aria-label="Close">×</button>
            </div>
            <div class="settings-section">
                <h3>Archive</h3>
                <label for="archive-auto-delete">Delete archived files automatically after</label>
                <select id="archive-auto-delete">
                    ${autoDeleteChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}
                </select>
                <p class="settings-help">Archived files stay locked for at least 15 days. A shorter period only applies to newly archived files.</p>
                <div class="settings-actions">
                    <button id="settings-save" class="archive-primary" type="button">Save</button>
                    <span id="settings-status" role="status"></span>
                </div>
            </div>
        </div>`);
    document.getElementById('settings-close')?.addEventListener('click', () => closeOverlay(settingsOverlay, settingsButton));
    document.getElementById('settings-save')?.addEventListener('click', () => { void saveSettings(); });
    // A new choice isn't saved yet, so clear "Saved"
    document.getElementById('archive-auto-delete')?.addEventListener('change', () => setText('settings-status', ''));

    // Escape closes whichever window is open
    document.addEventListener('keydown', (keyEvent) => {
        if (keyEvent.key !== 'Escape') return;
        if (archiveOverlay && !archiveOverlay.hidden) closeOverlay(archiveOverlay, archiveButton);
        if (settingsOverlay && !settingsOverlay.hidden) closeOverlay(settingsOverlay, settingsButton);
    });

    // Sent by archive.go whenever something is archived, restored or deleted
    EventsOn('archive-change', () => {
        if (archiveOverlay && !archiveOverlay.hidden) {
            void renderArchiveList();
        } else {
            void refreshArchiveCount();
        }
    });

    void refreshArchiveCount();
}

// Builds a hidden dark overlay with a window inside it
function createOverlay(innerHTML: string): HTMLDivElement {
    const overlay = document.createElement('div');
    overlay.className = 'archive-overlay';
    overlay.hidden = true;
    overlay.innerHTML = innerHTML;
    // Only the × button or the Esc key closes it, so a stray click won't
    document.body.appendChild(overlay);
    return overlay;
}

function closeOverlay(overlay: HTMLDivElement | null, openedBy: HTMLButtonElement | null) {
    if (overlay) overlay.hidden = true;
    openedBy?.focus();
}

async function openArchivePanel() {
    if (!archiveOverlay) return;
    archiveOverlay.hidden = false;
    setArchiveStatus('', false);
    document.getElementById('archive-panel-close')?.focus();
    await renderArchiveList();
}

// Updates the button label, for example "Archive (3)"
async function refreshArchiveCount() {
    try {
        const archivedFiles = await GetArchivedFiles();
        updateArchiveButton(archivedFiles.length);
    } catch {
        // The count is optional; the panel shows the real error when opened
    }
}

function updateArchiveButton(keptCount: number) {
    if (archiveButton) archiveButton.textContent = keptCount > 0 ? `Archive (${keptCount})` : 'Archive';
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

    let archivedFiles: main.ArchivedFile[];
    let settings: main.ArchiveSettings;
    try {
        [archivedFiles, settings] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (loadError) {
        archiveList.textContent = `Can't load the archive: ${loadError}`;
        return;
    }
    updateArchiveButton(archivedFiles.length);

    // The line under the title follows the Settings choice
    const subtitle = document.getElementById('archive-panel-subtitle');
    if (subtitle) {
        subtitle.textContent = settings.autoDeleteDays === 'off'
            ? 'Deleted files stay here and can be restored any time.'
            : `Deleted files stay here for ${settings.autoDeleteDays} days and can be restored any time.`;
    }

    // Summary tiles
    const verifiedCount = archivedFiles.filter(file => file.status === 'ok' && file.matchesOriginal).length;
    setText('archive-kept-count', `${archivedFiles.length} ${archivedFiles.length === 1 ? 'file' : 'files'}`);
    setText('archive-verified-count', String(verifiedCount));
    setText('archive-last-check', lastCheckTime ? formatTime(lastCheckTime) : 'Not yet');

    archiveList.replaceChildren();
    if (archivedFiles.length === 0) {
        const emptyState = document.createElement('div');
        emptyState.className = 'archive-empty';
        emptyState.append(
            createTextElement('p', 'archive-empty-title', 'Nothing in the archive'),
            createTextElement('p', '', 'Deleted, renamed or moved files show up here.'),
        );
        archiveList.appendChild(emptyState);
        return;
    }
    for (const archivedFile of archivedFiles) {
        archiveList.appendChild(buildArchiveRow(archivedFile));
    }
}

// One archived file: type chip, name and badge, details, lock line, buttons
function buildArchiveRow(archivedFile: main.ArchivedFile): HTMLElement {
    const row = document.createElement('div');
    row.className = 'archive-row';

    // Small chip with the file type, for example TXT or DOCX
    const extension = archivedFile.fileName.includes('.') ? archivedFile.fileName.split('.').pop()!.slice(0, 4).toUpperCase() : 'FILE';
    const typeChip = createTextElement('div', 'archive-type', extension);
    if (archivedFile.status !== 'ok') typeChip.classList.add('archive-type-problem');

    const details = document.createElement('div');
    details.className = 'archive-details';
    const nameLine = document.createElement('div');
    nameLine.className = 'archive-name-line';
    nameLine.append(createTextElement('span', 'archive-name', archivedFile.fileName), buildBadge(archivedFile));

    const reason = archivedFile.reason === 'deleted' ? 'Deleted' : 'Renamed or moved';
    const metaLine = createTextElement('p', 'archive-meta',
        `${reason} · ${formatSize(archivedFile.sizeBytes)} · ${formatTime(new Date(archivedFile.archivedAt))}`);
    const lockLine = createTextElement('p', 'archive-lock', describeLock(archivedFile));
    if (archivedFile.status !== 'ok') lockLine.classList.add('archive-lock-problem');
    details.append(nameLine, metaLine, lockLine);

    // Restore is the main action; it only works on an unchanged copy
    const restoreButton = createTextElement('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    restoreButton.type = 'button';
    if (archivedFile.status !== 'ok') {
        restoreButton.disabled = true;
        restoreButton.title = 'Copy changed or missing, so restore is blocked';
    }
    restoreButton.addEventListener('click', () => { void restoreFile(archivedFile, restoreButton); });

    // Delete stays locked until the lock period ends, then asks once more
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
    if (archivedFile.matchesOriginal) return createTextElement('span', 'archive-badge archive-badge-good', '✓ Verified');
    const savedBadge = createTextElement('span', 'archive-badge archive-badge-info', 'Saved');
    savedBadge.title = 'Saved from the last stored copy';
    return savedBadge;
}

// The line under each file that explains what happens next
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

// First click asks for confirmation, second click deletes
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

// Re-checks every archived copy's fingerprint
async function runArchiveCheck() {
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

async function openSettings() {
    if (!settingsOverlay) return;
    settingsOverlay.hidden = false;
    setText('settings-status', '');
    const dropdown = document.querySelector<HTMLSelectElement>('#archive-auto-delete');
    try {
        const settings = await GetArchiveSettings();
        if (dropdown) dropdown.value = settings.autoDeleteDays;
    } catch (loadError) {
        setText('settings-status', `Can't load settings: ${loadError}`);
    }
    dropdown?.focus();
}

async function saveSettings() {
    const dropdown = document.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!dropdown) return;
    try {
        await SaveArchiveSettings(dropdown.value);
        setText('settings-status', 'Saved');
        // Hide "Saved" again after 2 seconds
        window.clearTimeout(settingsStatusTimer);
        settingsStatusTimer = window.setTimeout(() => setText('settings-status', ''), 2000);
    } catch (saveError) {
        setText('settings-status', `Couldn't save: ${saveError}`);
    }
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

// File names are inserted as text, never as HTML
function createTextElement(tagName: string, className: string, text: string): HTMLElement {
    const element = document.createElement(tagName);
    if (className) element.className = className;
    element.textContent = text;
    return element;
}
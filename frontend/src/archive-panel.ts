/*
 * This Archive panel controller was written by Santosh Tripathee.
 * It manages the Archived Files modal and communicates with the archive
 * functions provided by the Go backend through Wails bindings.
 */

import {
    CheckArchiveCopyIntegrity,
    DeleteArchivedFilePermanently,
    GetArchivedFiles,
    GetArchiveSettings,
    RestoreArchivedFile,
} from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { Archive, createLucideIcon, X } from './icons';
import { setupInsightsPage } from './insights-page';
import { showConfirmDialog } from './ui-dialog';

import './archive-panel.css';


/*
 * Check whether the generated Wails Go bindings are currently available.
 * This prevents frontend code from calling backend methods before Wails
 * has mounted the Go API.
 */
const bindingsAvailable = () => Boolean((window as { go?: unknown }).go);


/*
 * Check whether the Wails runtime is available before registering
 * runtime event listeners.
 */
const runtimeAvailable = () => Boolean((window as { runtime?: unknown }).runtime);


/* References shared by the archive interface after it has been initialized. */
let navButton: HTMLButtonElement | null = null;
let modalEl: HTMLDialogElement | null = null;
let latestCheck: Date | null = null;


/*
 * Build the Archive modal, connect its controls, register backend event
 * listeners, and initialize the Archive count shown in the sidebar.
 */
export function setupArchivePanel() {
    navButton = document.querySelector<HTMLButtonElement>('#archive-button');
    navButton?.addEventListener('click', () => { void openArchiveModal(); });

    // Sync Insights adds its sidebar button right under Archive, so start it from here.
    setupInsightsPage();


    /*
     * Build the Archive interface dynamically using a native <dialog>.
     * Native dialog behavior gives the modal Escape-key support and a
     * browser-managed backdrop without requiring a separate overlay.
     */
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

        // Summary tiles show archive count, verified copies, and last integrity check.
        '<div class="archive-summary">',
        '<div class="archive-tile"><p>Kept</p><p id="archive-kept-count">0 files</p></div>',
        '<div class="archive-tile"><p>Verified</p><p id="archive-verified-count" class="archive-good">0</p></div>',
        '<div class="archive-tile archive-check-tile">',
        '<div><p>Last check</p><p id="archive-last-check">Not yet</p></div>',
        '<button id="archive-check-button" type="button">Check now</button>',
        '</div>',
        '</div>',

        // Operation messages and individual archived entries are inserted here.
        '<p id="archive-panel-status" role="status"></p>',
        '<div id="archive-list" class="archive-list"></div>',
        '</div>',
    ].join('');


    // Add the shared Lucide icons after the dialog structure has been created.
    modalEl.querySelector('#archive-dialog-icon')?.appendChild(createLucideIcon(Archive, { size: 16 }));
    modalEl.querySelector('#archive-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(modalEl);


    // Connect the visible dialog controls to their actions.
    document.getElementById('archive-panel-close')?.addEventListener('click', closeArchiveModal);
    document.getElementById('archive-check-button')?.addEventListener('click', () => { void runArchiveCheck(); });


    // Clicking directly on the dialog backdrop closes the Archive window.
    modalEl.addEventListener('click', (ev) => {
        if (ev.target === modalEl) closeArchiveModal();
    });


    // Return keyboard focus to the sidebar after the modal closes.
    modalEl.addEventListener('close', () => {
        navButton?.focus();
    });


    /*
     * Listen for archive changes produced by the backend.
     * If the Archive window is open, refresh the complete list.
     * Otherwise only update the sidebar count.
     */
    if (runtimeAvailable()) {
        EventsOn('archive-change', () => {
            if (modalEl?.open) {
                void renderArchiveList();
            } else {
                void refreshArchiveCount();
            }
        });
    }


    // Load the initial Archive count once the backend is ready.
    if (bindingsAvailable()) {
        void refreshArchiveCount();
    }
}


/*
 * Open the native Archive dialog, clear any previous status message,
 * place keyboard focus inside the modal, and load the newest archive data.
 */
async function openArchiveModal() {
    if (!modalEl) return;

    setArchiveStatus('', false);

    if (!modalEl.open) {
        modalEl.showModal();
    }

    document.getElementById('archive-panel-close')?.focus();
    await renderArchiveList();
}


/*
 * Close the Archive dialog when it is currently open.
 */
function closeArchiveModal() {
    if (modalEl?.open) modalEl.close();
}


/*
 * Request the current archive entries from the backend and update the
 * number displayed beside Archive in the navigation sidebar.
 */
async function refreshArchiveCount() {
    try {
        const items = await GetArchivedFiles();
        updateNavBadge(items.length);
    } catch {
        // Optional when backend bindings are not mounted yet.
    }
}


/*
 * Rebuild the Archive navigation button and add a count badge when at
 * least one archived item exists.
 */
function updateNavBadge(total: number) {
    if (!navButton) return;

    const iconWrap = document.createElement('span');
    iconWrap.className = 'nav-icon-slot';
    iconWrap.appendChild(createLucideIcon(Archive, { size: 16 }));

    const textWrap = document.createElement('span');
    textWrap.textContent = 'Archive';

    // Remove any old count before rebuilding the navigation content.
    navButton.replaceChildren(iconWrap, textWrap);

    if (total > 0) {
        navButton.appendChild(buildTextNode('span', 'archive-count-badge', String(total)));
    }
}


/*
 * Display a message inside the Archive modal and switch its appearance
 * between the normal success state and the error state.
 */
function setArchiveStatus(msg: string, isErr: boolean) {
    const statusEl = document.getElementById('archive-panel-status');
    if (!statusEl) return;

    statusEl.textContent = msg;
    statusEl.classList.toggle('archive-status-error', isErr);
}


/*
 * Load the current archived files and archive settings from the backend,
 * update the summary information, and rebuild the visible list of entries.
 */
async function renderArchiveList() {
    const listEl = document.getElementById('archive-list');
    if (!listEl) return;


    /*
     * If Wails bindings are not available, reset the Archive interface to a
     * safe empty state instead of attempting backend requests.
     */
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

    /*
     * Fetch the archive entries and retention settings at the same time.
     * Neither request depends on the other, so Promise.all avoids waiting
     * for one request to finish before starting the second.
     */
    try {
        [items, cfg] = await Promise.all([GetArchivedFiles(), GetArchiveSettings()]);
    } catch (err) {
        listEl.textContent = `Cannot load the archive: ${err}`;
        return;
    }


    updateNavBadge(items.length);


    // Explain the current retention setting at the top of the Archive dialog.
    writeLabel('archive-panel-subtitle', cfg.autoDeleteDays === 'off'
        ? 'Deleted files stay here and can be restored any time.'
        : `Deleted files stay here for ${cfg.autoDeleteDays} days and can be restored any time.`);


    /*
     * Only count an entry as verified when the backend reports a healthy
     * status and confirms that its stored contents still match the original.
     */
    const verifiedTotal = items.filter(entry => entry.status === 'ok' && entry.matchesOriginal).length;

    writeLabel('archive-kept-count', `${items.length} ${items.length === 1 ? 'file' : 'files'}`);
    writeLabel('archive-verified-count', String(verifiedTotal));
    writeLabel('archive-last-check', latestCheck ? formatTimestamp(latestCheck) : 'Not yet');


    // Clear the previous rows before rendering the latest backend state.
    listEl.replaceChildren();

    if (items.length === 0) {
        renderEmptyPlaceholder(listEl);
        return;
    }


    // Convert each backend archive record into one visible row.
    for (const entry of items) {
        listEl.appendChild(buildArchiveRow(entry));
    }
}


/*
 * Display the placeholder shown when FileSync currently has no archived
 * files or folders.
 */
function renderEmptyPlaceholder(container: HTMLElement) {
    const box = document.createElement('div');
    box.className = 'archive-empty';

    box.append(
        buildTextNode('p', 'archive-empty-title', 'Nothing in the archive'),
        buildTextNode('p', '', 'Archived files and folders appear here.'),
    );

    container.replaceChildren(box);
}


/*
 * Build one complete Archive row containing the item type, filename,
 * integrity state, metadata, retention information, and available actions.
 */
function buildArchiveRow(entry: main.ArchivedFile): HTMLElement {
    const row = document.createElement('div');
    row.className = 'archive-row';


    /*
     * Folder entries display DIR. Files display up to four characters from
     * their extension, while files without an extension use FILE.
     */
    const isDir = entry.reason === 'folder deleted';

    const extTag = isDir
        ? 'DIR'
        : entry.fileName.includes('.') ? entry.fileName.split('.').pop()!.slice(0, 4).toUpperCase() : 'FILE';

    const chip = buildTextNode('div', 'archive-type', extTag);

    if (entry.status !== 'ok') chip.classList.add('archive-type-problem');


    // Build the center section containing the file name and archive metadata.
    const details = document.createElement('div');
    details.className = 'archive-details';

    const titleRow = document.createElement('div');
    titleRow.className = 'archive-name-line';
    titleRow.append(
        buildTextNode('span', 'archive-name', entry.fileName),
        buildStatusBadge(entry),
    );


    /*
     * Convert backend archive reasons into shorter descriptions that are more
     * useful to the user. Deleted folders also show their original path.
     */
    const reasonText = isDir
        ? `Deleted folder · ${entry.originalPath}`
        : (entry.reason === 'deleted' || entry.reason === 'removed by user' ? 'Deleted' : 'Renamed or moved');

    const metaEl = buildTextNode(
        'p',
        'archive-meta',
        `${reasonText} · ${formatByteCount(entry.sizeBytes)} · ${formatTimestamp(new Date(entry.archivedAt))}`,
    );

    const lockEl = buildTextNode('p', 'archive-lock', formatRetentionNotice(entry));

    if (entry.status !== 'ok') lockEl.classList.add('archive-lock-problem');

    details.append(titleRow, metaEl, lockEl);


    /*
     * Restoration is blocked when the archived copy is missing or has changed.
     * This prevents an untrusted archive payload from being restored into
     * Synced Files.
     */
    const restoreBtn = buildTextNode('button', 'archive-primary', 'Restore') as HTMLButtonElement;
    restoreBtn.type = 'button';

    if (entry.status !== 'ok') {
        restoreBtn.disabled = true;
        restoreBtn.title = 'Copy changed or missing, so restore is blocked';
    }

    restoreBtn.addEventListener('click', () => {
        void handleRestore(entry, restoreBtn);
    });


    // Keep the delete action visible while the archive protects this copy.
    const deleteBtn = buildTextNode('button', 'archive-delete', 'Delete permanently') as HTMLButtonElement;
    deleteBtn.type = 'button';

    /*
     * The backend determines when the minimum retention period has ended.
     * Until then the permanent Delete button remains visible but disabled.
     */
    deleteBtn.disabled = !entry.canDeletePermanently;
    deleteBtn.title = lockEl.textContent ?? '';

    deleteBtn.addEventListener('click', () => {
        void handleDelete(entry, deleteBtn);
    });


    const btnGroup = document.createElement('div');
    btnGroup.className = 'archive-actions';
    btnGroup.append(restoreBtn, deleteBtn);

    row.append(chip, details, btnGroup);
    return row;
}


/*
 * Translate the backend archive status into the colored status badge shown
 * beside each archived filename.
 */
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

            badge.title = entry.reason === 'folder deleted'
                ? 'Saved from the workspace folder'
                : 'Saved from the last stored copy';

            return badge;
    }
}


/*
 * Build the retention message displayed under each archive entry.
 * The message can include integrity problems, deletion lock dates,
 * or automatic deletion information.
 */
function formatRetentionNotice(entry: main.ArchivedFile): string {
    const notices: string[] = [];

    if (entry.status === 'missing') {
        notices.push('Archived copy was removed outside FileSync');
    }

    if (entry.status === 'changed') {
        notices.push('Archived copy was changed outside FileSync, so restore is blocked');
    }


    // Format the backend retention deadline using the local device date format.
    const deadline = new Date(entry.retainUntil);

    if (!entry.canDeletePermanently && !Number.isNaN(deadline.getTime())) {
        const date = deadline.toLocaleDateString([], {
            year: 'numeric',
            month: 'short',
            day: 'numeric',
        });

        notices.push(
            entry.autoDelete
                ? `Auto-delete scheduled for ${date}`
                : `Locked until ${date}`,
        );

    } else if (!entry.canDeletePermanently) {
        notices.push('Locked');

    } else if (entry.autoDelete) {
        notices.push('Deletes automatically soon');
    }


    return notices.join(' · ') || 'Kept until deleted';
}


/*
 * Restore one valid archived item through the Go backend and refresh the
 * Archive list after the operation completes.
 */
async function handleRestore(entry: main.ArchivedFile, btn: HTMLButtonElement) {
    // Prevent the user from submitting the same restore request more than once.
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


/*
 * Confirm and permanently remove an Archive entry after the backend's
 * retention rules allow deletion.
 */
async function handleDelete(entry: main.ArchivedFile, btn: HTMLButtonElement) {
    if (btn.disabled) return;


    // Explain whether the destructive action affects a file or an entire folder.
    const description = entry.reason === 'folder deleted'
        ? 'This folder and its contents'
        : 'This file';


    /*
     * Permanent deletion requires an explicit confirmation because the
     * retained copy can no longer be restored from this device afterward.
     */
    const confirmed = await showConfirmDialog({
        title: 'Delete permanently?',
        message: `Remove “${entry.fileName}” from the archive on this device? ${description} can no longer be restored from this archive. Other devices keep their copies.`,
        confirmLabel: 'Delete permanently',
        variant: 'danger',
    });

    if (!confirmed) return;


    // Prevent repeat requests while the backend removes the archived copy.
    btn.disabled = true;
    btn.textContent = 'Deleting…';

    try {
        await DeleteArchivedFilePermanently(entry.id);

        setArchiveStatus(
            `Permanently deleted ${entry.fileName} from this device’s archive.`,
            false,
        );

    } catch (err) {
        setArchiveStatus(`Couldn't delete ${entry.fileName}: ${err}`, true);
    }

    await renderArchiveList();
}


/*
 * Ask the backend to verify all current archive copies and report how many
 * entries are healthy, changed, or missing.
 */
async function runArchiveCheck() {
    if (!bindingsAvailable()) return;

    const btn = document.querySelector<HTMLButtonElement>('#archive-check-button');

    // Disable the button while the integrity scan is running.
    if (btn) {
        btn.disabled = true;
        btn.textContent = 'Checking…';
    }


    try {
        const res = await CheckArchiveCopyIntegrity();

        latestCheck = new Date();

        // Both changed and missing copies are treated as archive integrity issues.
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

        // Restore the control even when the backend check fails.
        if (btn) {
            btn.disabled = false;
            btn.textContent = 'Check now';
        }
    }


    // Integrity checking may change the status badge of existing entries.
    await renderArchiveList();
}


/*
 * Write a plain text value into an Archive interface element by ID.
 */
function writeLabel(id: string, value: string) {
    const el = document.getElementById(id);
    if (el) el.textContent = value;
}


/*
 * Convert a byte count into a compact value suitable for the Archive list.
 */
function formatByteCount(bytes: number): string {
    if (bytes < 1024) return `${bytes} bytes`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}


/*
 * Convert an archive Date into a short timestamp using the device's locale.
 */
function formatTimestamp(dt: Date): string {
    return Number.isNaN(dt.getTime())
        ? ''
        : dt.toLocaleString([], {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        });
}


/*
 * Create a DOM element with an optional CSS class and plain text content.
 * Using textContent keeps filenames and messages from being interpreted
 * as HTML markup.
 */
function buildTextNode(tag: string, className: string, content: string): HTMLElement {
    const el = document.createElement(tag);

    if (className) el.className = className;

    el.textContent = content;
    return el;
}
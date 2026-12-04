// Author: Santosh Tripathee
// Conflict resolution dialog and alert banner controller.

import { GetConflictDetails, GetConflicts, GetRegisteredDevices, GetRegistrationStatus, ResolveConflict } from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { AlertTriangle, ArrowLeftRight, Check, Copy, Download, Laptop, ShieldCheck, X, createLucideIcon } from './icons';

import './conflict-panel.css';

const bindingsReady = () => Boolean((window as { go?: unknown }).go);
const runtimeReady = () => Boolean((window as { runtime?: unknown }).runtime);

const RESOLUTION_OPTIONS = [
    {
        choice: 'keep-both', title: 'Keep both', icon: Copy, tone: 'green', recommended: true,
        describe: (fileName: string, peerLabel: string) => `This device's version stays. ${peerLabel}'s is saved as ${conflictCopyFilename(fileName)}`,
    },
    {
        choice: 'keep-mine', title: 'Keep mine', icon: Laptop, tone: 'blue', recommended: false,
        describe: (_fileName: string, peerLabel: string) => `This device's version stays. ${peerLabel}'s stays archived`,
    },
    {
        choice: 'use-incoming', title: 'Use incoming', icon: Download, tone: 'amber', recommended: false,
        describe: (_fileName: string, peerLabel: string) => `${peerLabel}'s version replaces this one. This one is backed up first`,
    },
] as const;

const OUTCOME_HEADINGS: Record<string, string> = {
    'keep-both': 'Kept both versions',
    'keep-mine': 'Kept my version',
    'use-incoming': 'Using the other version',
};

let navBtn: HTMLButtonElement | null = null;
let alertBackdrop: HTMLDivElement | null = null;
let modalDialog: HTMLDialogElement | null = null;
let toastEl: HTMLDivElement | null = null;
let toastTimer: number | undefined;

export function setupConflictPanel() {
    navBtn = document.querySelector<HTMLButtonElement>('#conflicts-button');
    navBtn?.addEventListener('click', () => { void openConflictModal(); });

    alertBackdrop = document.createElement('div');
    alertBackdrop.className = 'conflict-backdrop';
    alertBackdrop.hidden = true;
    alertBackdrop.innerHTML = [
        '<div class="conflict-banner" role="alertdialog" aria-modal="true" aria-labelledby="conflict-banner-title">',
        '<div id="conflict-banner-icon" class="conflict-banner-icon"></div>',
        '<p class="conflict-banner-title" id="conflict-banner-title">CONFLICT DETECTED</p>',
        '<div class="conflict-banner-actions">',
        '<button id="conflict-take-action" class="conflict-button-danger" type="button">Take action</button>',
        '<button id="conflict-review-later" class="conflict-button-plain" type="button">Review later</button>',
        '</div>',
        '</div>',
    ].join('');
    alertBackdrop.querySelector('#conflict-banner-icon')?.appendChild(createLucideIcon(ArrowLeftRight, { size: 22 }));
    document.body.appendChild(alertBackdrop);

    modalDialog = document.createElement('dialog');
    modalDialog.id = 'conflict-dialog';
    modalDialog.className = 'conflict-dialog';
    modalDialog.setAttribute('aria-labelledby', 'conflict-panel-heading');
    modalDialog.innerHTML = [
        '<div class="conflict-panel-shell">',
        '<div class="conflict-panel-topbar">',
        '<div class="conflict-panel-heading-group">',
        '<span id="conflict-dialog-icon" class="icon-slot-16"></span>',
        '<span id="conflict-panel-topbar-label">Synchronization Conflicts</span>',
        '</div>',
        '<button id="conflict-panel-close" class="conflict-close-button" type="button" aria-label="Close conflicts dialog"></button>',
        '</div>',
        '<div id="conflict-panel-body" class="conflict-panel-body"></div>',
        '</div>',
    ].join('');
    modalDialog.querySelector('#conflict-dialog-icon')?.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    modalDialog.querySelector('#conflict-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(modalDialog);

    toastEl = document.createElement('div');
    toastEl.className = 'conflict-done';
    toastEl.setAttribute('role', 'status');
    toastEl.hidden = true;
    document.body.appendChild(toastEl);

    document.getElementById('conflict-panel-close')?.addEventListener('click', closeConflictModal);
    document.getElementById('conflict-take-action')?.addEventListener('click', () => {
        dismissAlertBanner();
        void openConflictModal();
    });
    document.getElementById('conflict-review-later')?.addEventListener('click', dismissAlertBanner);

    modalDialog.addEventListener('click', (ev) => {
        if (ev.target === modalDialog) closeConflictModal();
    });
    modalDialog.addEventListener('close', () => {
        navBtn?.focus();
    });

    if (runtimeReady()) {
        EventsOn('conflict-detected', () => {
            void syncConflictBadge();
            if (modalDialog?.open) {
                void renderActiveConflict();
            } else {
                revealAlertBanner();
            }
        });
    }

    if (bindingsReady()) {
        void syncConflictBadge();
    }
}

function revealAlertBanner() {
    if (alertBackdrop) alertBackdrop.hidden = false;
    document.getElementById('conflict-take-action')?.focus();
}

function dismissAlertBanner() {
    if (alertBackdrop) alertBackdrop.hidden = true;
}

async function openConflictModal() {
    if (!modalDialog) return;
    dismissAlertBanner();
    if (!modalDialog.open) {
        modalDialog.showModal();
    }
    await renderActiveConflict();
}

function closeConflictModal() {
    if (modalDialog?.open) modalDialog.close();
}

function setNavBadgeCount(pending: number) {
    if (!navBtn) return;
    const iconWrap = document.createElement('span');
    iconWrap.className = 'nav-icon-slot';
    iconWrap.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));

    const labelWrap = document.createElement('span');
    labelWrap.textContent = 'Conflicts';

    navBtn.replaceChildren(iconWrap, labelWrap);
    if (pending > 0) {
        navBtn.appendChild(buildTextEl('span', 'conflict-count-badge', String(pending)));
    }
    navBtn.classList.toggle('has-conflicts', pending > 0);
}

async function syncConflictBadge() {
    try {
        const list = await GetConflicts();
        setNavBadgeCount(list.length);
    } catch (err) {
        if (navBtn) navBtn.title = `Cannot load conflicts: ${err}`;
    }
}

async function renderActiveConflict() {
    const bodyEl = document.getElementById('conflict-panel-body');
    if (!bodyEl) return;

    if (!bindingsReady()) {
        setNavBadgeCount(0);
        bodyEl.replaceChildren(buildEmptyConflictState());
        return;
    }

    let pending: main.ConflictRecord[];
    try {
        pending = await GetConflicts();
    } catch (err) {
        bodyEl.textContent = `Cannot load conflicts: ${err}`;
        return;
    }
    setNavBadgeCount(pending.length);

    if (pending.length === 0) {
        bodyEl.replaceChildren(buildEmptyConflictState());
        return;
    }

    const head = pending[0];
    const [peerNames, localName] = await Promise.all([fetchPeerNameMap(), fetchLocalDeviceName()]);
    let details: main.ConflictDetails | null = null;
    try {
        details = await GetConflictDetails(head.id);
    } catch {
        // Metadata preview is optional.
    }
    bodyEl.replaceChildren(buildConflictComparisonView(head, pending.length, details, peerNames, localName));
    bodyEl.querySelector<HTMLButtonElement>('.conflict-button-primary')?.focus();
}

function buildEmptyConflictState(): HTMLElement {
    const box = document.createElement('div');
    box.className = 'conflict-empty';
    box.append(
        buildTextEl('p', 'conflict-empty-title', 'No conflicts are waiting for a decision.'),
        buildTextEl('p', '', 'Files modified independently on two devices appear here.'),
        buildButtonEl('Close', 'conflict-button-plain', closeConflictModal),
    );
    return box;
}

function buildConflictComparisonView(
    record: main.ConflictRecord,
    totalPending: number,
    details: main.ConflictDetails | null,
    peerNames: Map<string, string>,
    localName: string,
): HTMLElement {
    const senderLabel = formatPeerLabel(record.senderDeviceId, peerNames);
    const root = document.createElement('div');

    const header = document.createElement('div');
    header.className = 'conflict-header';

    const iconWrap = document.createElement('div');
    iconWrap.className = 'conflict-header-icon';
    iconWrap.appendChild(createLucideIcon(ArrowLeftRight, { size: 18 }));

    const titleBlock = document.createElement('div');
    titleBlock.className = 'conflict-header-text';
    const heading = buildTextEl('h2', '', 'A file was changed on 2 devices');
    heading.id = 'conflict-panel-heading';

    const fileRow = document.createElement('p');
    fileRow.className = 'conflict-file-line';
    fileRow.append(buildTextEl('span', 'conflict-muted', 'File name: '), buildTextEl('span', 'conflict-file-name', record.fileId));
    titleBlock.append(heading, fileRow, buildTextEl('p', 'conflict-muted conflict-small', 'Both versions are safe. Pick which one to keep.'));
    header.append(iconWrap, titleBlock, buildTextEl('span', 'conflict-counter', `1 of ${totalPending}`));

    const comparisonGrid = document.createElement('div');
    comparisonGrid.className = 'conflict-versions';
    comparisonGrid.append(
        buildSideCard('mine', localName ? `This device · ${localName}` : 'This device', details?.mine),
        buildSideCard('other', `From ${senderLabel}`, details?.other),
    );

    const actionsList = document.createElement('div');
    actionsList.className = 'conflict-choices';
    for (const opt of RESOLUTION_OPTIONS) {
        const row = document.createElement('div');
        row.className = 'conflict-choice';

        const badge = document.createElement('div');
        badge.className = `conflict-choice-icon tone-${opt.tone}`;
        badge.appendChild(createLucideIcon(opt.icon, { size: 16 }));

        const copy = document.createElement('div');
        copy.className = 'conflict-choice-text';
        const titleEl = buildTextEl('p', 'conflict-choice-title', opt.title);
        if (opt.recommended) titleEl.appendChild(buildTextEl('span', 'conflict-recommended', 'Recommended'));
        copy.append(titleEl, buildTextEl('p', 'conflict-muted conflict-small', opt.describe(record.fileId, senderLabel)));

        const actionBtn = buildButtonEl(
            opt.title,
            opt.recommended ? 'conflict-button-primary' : 'conflict-button-plain',
            () => { void applyResolutionChoice(record, opt.choice, actionsList); },
        );
        row.append(badge, copy, actionBtn);
        actionsList.appendChild(row);
    }

    const footer = document.createElement('div');
    footer.className = 'conflict-footer';
    const note = document.createElement('p');
    note.className = 'conflict-muted conflict-small conflict-safe';
    note.append(createLucideIcon(ShieldCheck, { size: 14 }), document.createTextNode(` Nothing is deleted · Detected ${formatIsoTime(record.detectedAt)}`));
    footer.append(note, buildButtonEl('Decide later', 'conflict-button-plain', closeConflictModal));

    const statusLine = document.createElement('p');
    statusLine.id = 'conflict-panel-status';
    statusLine.setAttribute('role', 'status');

    root.append(header, comparisonGrid, actionsList, statusLine, footer);
    return root;
}

function buildSideCard(side: 'mine' | 'other', heading: string, info: main.VersionDetails | undefined): HTMLElement {
    const card = document.createElement('div');
    card.className = `conflict-version owner-${side}`;
    const inner = document.createElement('div');
    inner.className = 'conflict-version-body';
    inner.appendChild(buildTextEl('p', 'conflict-version-label', heading));
    if (info?.found) {
        inner.appendChild(buildTextEl('p', 'conflict-version-meta', `${formatByteSize(info.sizeBytes)} · ${formatIsoTime(info.modifiedAt)}`));
        inner.appendChild(info.preview
            ? buildTextEl('pre', 'conflict-preview', info.preview)
            : buildTextEl('p', 'conflict-preview conflict-preview-none', 'No preview for this file type'));
    } else {
        inner.appendChild(buildTextEl('p', 'conflict-version-meta', 'Details not available'));
    }
    card.appendChild(inner);
    return card;
}

async function applyResolutionChoice(record: main.ConflictRecord, choice: string, actionsContainer: HTMLElement) {
    actionsContainer.querySelectorAll('button').forEach(btn => { btn.disabled = true; });
    try {
        const outcome = await ResolveConflict(record.id, choice);
        window.dispatchEvent(new CustomEvent('filesync:conflict-resolved', { detail: { fileId: record.fileId, choice } }));
        displayToast(OUTCOME_HEADINGS[choice] ?? 'Done', outcome.saved ?? []);
        const left = await GetConflicts();
        setNavBadgeCount(left.length);
        if (left.length === 0) {
            closeConflictModal();
        } else {
            await renderActiveConflict();
        }
    } catch (err) {
        const statusEl = document.getElementById('conflict-panel-status');
        if (statusEl) statusEl.textContent = `Couldn't finish this choice for ${record.fileId}: ${err}`;
        actionsContainer.querySelectorAll('button').forEach(btn => { btn.disabled = false; });
    }
}

function displayToast(heading: string, preserved: main.SavedVersion[]) {
    if (!toastEl) return;
    toastEl.replaceChildren();

    const iconWrap = document.createElement('div');
    iconWrap.className = 'conflict-done-icon';
    iconWrap.appendChild(createLucideIcon(Check, { size: 15 }));

    const body = document.createElement('div');
    body.className = 'conflict-done-text';
    body.appendChild(buildTextEl('p', 'conflict-done-title', heading));
    if (preserved.length > 0) {
        body.appendChild(buildTextEl('p', 'conflict-muted conflict-small', 'Saved:'));
        const list = document.createElement('div');
        list.className = 'conflict-saved-list';
        for (const item of preserved) {
            list.append(
                buildTextEl('span', `conflict-saved-owner owner-${item.owner}`, item.owner === 'mine' ? 'Mine' : 'Other'),
                buildTextEl('span', 'conflict-saved-path', item.path),
            );
        }
        body.appendChild(list);
    }
    toastEl.append(iconWrap, body);
    toastEl.hidden = false;
    window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(() => { if (toastEl) toastEl.hidden = true; }, 6000);
}

async function fetchPeerNameMap(): Promise<Map<string, string>> {
    const map = new Map<string, string>();
    try {
        const deadline = new Promise<never>((_, reject) => {
            window.setTimeout(() => reject(new Error('timed out')), 1500);
        });
        const peers = await Promise.race([GetRegisteredDevices(), deadline]);
        for (const peer of peers) {
            map.set(peer.id, peer.name);
        }
    } catch {
        // Fall back to truncated IDs if coordinator lookup stalls.
    }
    return map;
}

async function fetchLocalDeviceName(): Promise<string> {
    try {
        const st = await GetRegistrationStatus();
        return st.deviceName ?? '';
    } catch {
        return '';
    }
}

function formatPeerLabel(deviceID: string, map: Map<string, string>): string {
    if (!deviceID) return 'the other device';
    return map.get(deviceID) ?? `Device ${deviceID.slice(0, 8)}`;
}

function conflictCopyFilename(fileName: string): string {
    const dotIdx = fileName.lastIndexOf('.');
    return dotIdx > 0 ? `${fileName.slice(0, dotIdx)} (conflict copy)${fileName.slice(dotIdx)}` : `${fileName} (conflict copy)`;
}

function formatByteSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} bytes`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function formatIsoTime(iso: string): string {
    const parsed = new Date(iso);
    return Number.isNaN(parsed.getTime()) ? iso : parsed.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

function buildButtonEl(label: string, className: string, handler: () => void): HTMLButtonElement {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = className;
    btn.textContent = label;
    btn.addEventListener('click', handler);
    return btn;
}

function buildTextEl(tag: string, className: string, content: string): HTMLElement {
    const el = document.createElement(tag);
    if (className) el.className = className;
    el.textContent = content;
    return el;
}

// Author: Santosh Tripathee
// Conflict notification interface using native HTML <dialog> and Lucide icons.
// When a conflict is detected, a "CONFLICT DETECTED" banner drops down at the
// top. "Take action" opens the conflict dialog with both versions side by
// side and the three choices: Keep both, Keep mine, and Use incoming. After a
// choice, a short notice shows where each version was saved.
// The Go side is in conflictScreen.go, conflictActions.go, conflictDetails.go,
// conflictLog.go, and conflictNotify.go.

import { GetConflictDetails, GetConflicts, GetRegisteredDevices, GetRegistrationStatus, ResolveConflict } from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { AlertTriangle, ArrowLeftRight, Check, Copy, Download, Laptop, ShieldCheck, X, createLucideIcon } from './icons';

import './conflict-panel.css';

function hasGoBindings(): boolean {
    return Boolean((window as { go?: unknown }).go);
}

function hasWailsRuntime(): boolean {
    return Boolean((window as { runtime?: unknown }).runtime);
}

// The three choices. The values match the constants in conflictScreen.go.
const conflictChoices = [
    {
        choice: 'keep-both', title: 'Keep both', icon: Copy, tone: 'green', recommended: true,
        describe: (fileName: string, otherDevice: string) => `This device's version stays. ${otherDevice}'s is saved as ${copyName(fileName)}`,
    },
    {
        choice: 'keep-mine', title: 'Keep mine', icon: Laptop, tone: 'blue', recommended: false,
        describe: (_fileName: string, otherDevice: string) => `This device's version stays. ${otherDevice}'s stays archived`,
    },
    {
        choice: 'use-incoming', title: 'Use incoming', icon: Download, tone: 'amber', recommended: false,
        describe: (_fileName: string, otherDevice: string) => `${otherDevice}'s version replaces this one. This one is backed up first`,
    },
] as const;

// Title of the notice shown after each choice
const doneTitles: Record<string, string> = {
    'keep-both': 'Kept both versions',
    'keep-mine': 'Kept my version',
    'use-incoming': 'Using the other version',
};

let conflictsButton: HTMLButtonElement | null = null;
let conflictBanner: HTMLDivElement | null = null;
let conflictDialog: HTMLDialogElement | null = null;
let doneNotice: HTMLDivElement | null = null;
let doneNoticeTimer: number | undefined;

// main-window.ts calls this once, after the main window is on the screen
export function setupConflictPanel() {
    conflictsButton = document.querySelector<HTMLButtonElement>('#conflicts-button');
    conflictsButton?.addEventListener('click', () => { void openConflictPanel(); });

    // Banner at the top when a conflict is detected, over a blurred backdrop.
    // It has no close button: the user picks Take action or Review later.
    conflictBanner = document.createElement('div');
    conflictBanner.className = 'conflict-backdrop';
    conflictBanner.hidden = true;
    conflictBanner.innerHTML = `
        <div class="conflict-banner" role="alertdialog" aria-modal="true" aria-labelledby="conflict-banner-title">
            <div id="conflict-banner-icon" class="conflict-banner-icon"></div>
            <p class="conflict-banner-title" id="conflict-banner-title">CONFLICT DETECTED</p>
            <div class="conflict-banner-actions">
                <button id="conflict-take-action" class="conflict-button-danger" type="button">Take action</button>
                <button id="conflict-review-later" class="conflict-button-plain" type="button">Review later</button>
            </div>
        </div>`;
    conflictBanner.querySelector('#conflict-banner-icon')?.appendChild(createLucideIcon(ArrowLeftRight, { size: 22 }));
    document.body.appendChild(conflictBanner);

    // Native modal <dialog>, hidden until Take action or the Conflicts button is clicked
    conflictDialog = document.createElement('dialog');
    conflictDialog.id = 'conflict-dialog';
    conflictDialog.className = 'conflict-dialog';
    conflictDialog.setAttribute('aria-labelledby', 'conflict-panel-heading');
    conflictDialog.innerHTML = `
        <div class="conflict-panel-shell">
            <div class="conflict-panel-topbar">
                <div class="conflict-panel-heading-group">
                    <span id="conflict-dialog-icon" class="icon-slot-16"></span>
                    <span id="conflict-panel-topbar-label">Synchronization Conflicts</span>
                </div>
                <button id="conflict-panel-close" class="conflict-close-button" type="button" aria-label="Close conflicts dialog"></button>
            </div>
            <div id="conflict-panel-body" class="conflict-panel-body"></div>
        </div>`;
    conflictDialog.querySelector('#conflict-dialog-icon')?.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    conflictDialog.querySelector('#conflict-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(conflictDialog);

    // Notice after a choice, at the top center, showing where each version was saved
    doneNotice = document.createElement('div');
    doneNotice.className = 'conflict-done';
    doneNotice.setAttribute('role', 'status');
    doneNotice.hidden = true;
    document.body.appendChild(doneNotice);

    document.getElementById('conflict-panel-close')?.addEventListener('click', closeConflictPanel);
    document.getElementById('conflict-take-action')?.addEventListener('click', () => {
        hideBanner();
        void openConflictPanel();
    });
    document.getElementById('conflict-review-later')?.addEventListener('click', hideBanner);

    // Clicking the ::backdrop closes the native dialog; Escape is handled natively by <dialog>
    conflictDialog.addEventListener('click', (clickEvent) => {
        if (clickEvent.target === conflictDialog) closeConflictPanel();
    });
    conflictDialog.addEventListener('close', () => {
        conflictsButton?.focus();
    });

    // Sent by conflictNotify.go the moment a conflict is detected
    if (hasWailsRuntime()) {
        EventsOn('conflict-detected', () => {
            void refreshConflictCount();
            if (conflictDialog?.open) {
                void renderConflictPanel();
            } else {
                showBanner();
            }
        });
    }

    // Show the count for conflicts saved before the app was started
    if (hasGoBindings()) {
        void refreshConflictCount();
    }
}

function showBanner() {
    if (conflictBanner) conflictBanner.hidden = false;
    document.getElementById('conflict-take-action')?.focus();
}

function hideBanner() {
    if (conflictBanner) conflictBanner.hidden = true;
}

async function openConflictPanel() {
    if (!conflictDialog) return;
    hideBanner();
    if (!conflictDialog.open) {
        conflictDialog.showModal();
    }
    await renderConflictPanel();
}

function closeConflictPanel() {
    if (!conflictDialog) return;
    if (conflictDialog.open) {
        conflictDialog.close();
    }
}

function updateConflictsButton(openCount: number) {
    if (!conflictsButton) return;
    const iconSlot = document.createElement('span');
    iconSlot.className = 'nav-icon-slot';
    iconSlot.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));

    const label = document.createElement('span');
    label.textContent = 'Conflicts';

    conflictsButton.replaceChildren(iconSlot, label);
    if (openCount > 0) {
        const badge = document.createElement('span');
        badge.className = 'conflict-count-badge';
        badge.textContent = String(openCount);
        conflictsButton.appendChild(badge);
    }
    conflictsButton.classList.toggle('has-conflicts', openCount > 0);
}

async function refreshConflictCount() {
    try {
        const openConflicts = await GetConflicts();
        updateConflictsButton(openConflicts.length);
    } catch (conflictCountError) {
        if (conflictsButton) conflictsButton.title = `Cannot load conflicts: ${conflictCountError}`;
    }
}

// Draws the first open conflict. After a choice, the next one shows up.
async function renderConflictPanel() {
    const panelBody = document.getElementById('conflict-panel-body');
    if (!panelBody) return;

    if (!hasGoBindings()) {
        updateConflictsButton(0);
        panelBody.replaceChildren(buildEmptyState());
        return;
    }

    let openConflicts: main.ConflictRecord[];
    try {
        openConflicts = await GetConflicts();
    } catch (conflictLoadingError) {
        panelBody.textContent = `Cannot load conflicts: ${conflictLoadingError}`;
        return;
    }
    updateConflictsButton(openConflicts.length);

    if (openConflicts.length === 0) {
        panelBody.replaceChildren(buildEmptyState());
        return;
    }

    const conflict = openConflicts[0];
    const [deviceNames, thisDeviceName] = await Promise.all([loadDeviceNames(), loadThisDeviceName()]);
    let details: main.ConflictDetails | null = null;
    try {
        details = await GetConflictDetails(conflict.id);
    } catch {
        // The panel still works without size, time and preview
    }
    panelBody.replaceChildren(buildConflictView(conflict, openConflicts.length, details, deviceNames, thisDeviceName));
    panelBody.querySelector<HTMLButtonElement>('.conflict-button-primary')?.focus();
}

function buildEmptyState(): HTMLElement {
    const emptyState = document.createElement('div');
    emptyState.className = 'conflict-empty';
    emptyState.append(
        createTextElement('p', 'conflict-empty-title', 'No conflicts are waiting for a decision.'),
        createTextElement('p', '', 'Files modified independently on two devices appear here.'),
    );
    const closeButton = createButton('Close', 'conflict-button-plain', closeConflictPanel);
    emptyState.appendChild(closeButton);
    return emptyState;
}

// Header, both versions, the three choices, and the footer
function buildConflictView(conflict: main.ConflictRecord, openCount: number,
    details: main.ConflictDetails | null, deviceNames: Map<string, string>, thisDeviceName: string): HTMLElement {
    const otherDevice = details?.senderDeviceName || describeDevice(conflict.senderDeviceId, deviceNames);
    const view = document.createElement('div');

    // Header
    const header = document.createElement('div');
    header.className = 'conflict-header';
    const headerIcon = document.createElement('div');
    headerIcon.className = 'conflict-header-icon';
    headerIcon.appendChild(createLucideIcon(ArrowLeftRight, { size: 18 }));
    const headerText = document.createElement('div');
    headerText.className = 'conflict-header-text';
    const title = createTextElement('h2', '', 'A file was changed on 2 devices');
    title.id = 'conflict-panel-heading';
    const fileLine = document.createElement('p');
    fileLine.className = 'conflict-file-line';
    fileLine.append(createTextElement('span', 'conflict-muted', 'File name: '), createTextElement('span', 'conflict-file-name', conflict.fileId));
    headerText.append(title, fileLine, createTextElement('p', 'conflict-muted conflict-small', 'Both versions are safe. Pick which one to keep.'));
    header.append(headerIcon, headerText, createTextElement('span', 'conflict-counter', `1 of ${openCount}`));

    // Both versions side by side
    const versions = document.createElement('div');
    versions.className = 'conflict-versions';
    versions.append(
        buildVersionCard('mine', thisDeviceName ? `This device · ${thisDeviceName}` : 'This device', details?.mine),
        buildVersionCard('other', `From ${otherDevice}`, details?.other),
    );

    // The three choices
    const choices = document.createElement('div');
    choices.className = 'conflict-choices';
    for (const option of conflictChoices) {
        const row = document.createElement('div');
        row.className = 'conflict-choice';
        const icon = document.createElement('div');
        icon.className = `conflict-choice-icon tone-${option.tone}`;
        icon.appendChild(createLucideIcon(option.icon, { size: 16 }));
        const text = document.createElement('div');
        text.className = 'conflict-choice-text';
        const choiceTitle = createTextElement('p', 'conflict-choice-title', option.title);
        if (option.recommended) choiceTitle.appendChild(createTextElement('span', 'conflict-recommended', 'Recommended'));
        text.append(choiceTitle, createTextElement('p', 'conflict-muted conflict-small', option.describe(conflict.fileId, otherDevice)));
        const button = createButton(option.title, option.recommended ? 'conflict-button-primary' : 'conflict-button-plain',
            () => { void resolveConflict(conflict, option.choice, choices); });
        row.append(icon, text, button);
        choices.appendChild(row);
    }

    // Footer
    const footer = document.createElement('div');
    footer.className = 'conflict-footer';
    const safeNote = document.createElement('p');
    safeNote.className = 'conflict-muted conflict-small conflict-safe';
    safeNote.appendChild(createLucideIcon(ShieldCheck, { size: 14 }));
    safeNote.appendChild(document.createTextNode(` Nothing is deleted · Detected ${formatTime(conflict.detectedAt)}`));
    footer.append(safeNote, createButton('Decide later', 'conflict-button-plain', closeConflictPanel));

    const status = document.createElement('p');
    status.id = 'conflict-panel-status';
    status.setAttribute('role', 'status');

    view.append(header, versions, choices, status, footer);
    return view;
}

// One version: colored top accent, device label, size and time, first lines
function buildVersionCard(owner: 'mine' | 'other', label: string, details: main.VersionDetails | undefined): HTMLElement {
    const card = document.createElement('div');
    card.className = `conflict-version owner-${owner}`;
    const body = document.createElement('div');
    body.className = 'conflict-version-body';
    body.appendChild(createTextElement('p', 'conflict-version-label', label));
    if (details?.found) {
        body.appendChild(createTextElement('p', 'conflict-version-meta', `${formatSize(details.sizeBytes)} · ${formatTime(details.modifiedAt)}`));
        const hash = createTextElement('p', 'conflict-version-hash', `SHA-256: ${details.sha256 || 'Unavailable'}`);
        hash.title = details.sha256 || '';
        body.appendChild(hash);
        body.appendChild(details.preview
            ? createTextElement('pre', 'conflict-preview', details.preview)
            : createTextElement('p', 'conflict-preview conflict-preview-none', 'No preview for this file type'));
    } else {
        body.appendChild(createTextElement('p', 'conflict-version-meta', 'Details not available'));
    }
    card.appendChild(body);
    return card;
}

// Runs when a choice button is clicked
async function resolveConflict(conflict: main.ConflictRecord, choice: string, choices: HTMLElement) {
    // Prevents a double click while Go is working
    choices.querySelectorAll('button').forEach(button => { button.disabled = true; });
    try {
        const resolution = await ResolveConflict(conflict.id, choice);
        showDoneNotice(doneTitles[choice] ?? 'Done', resolution.saved ?? []);
        const remaining = await GetConflicts();
        updateConflictsButton(remaining.length);
        if (remaining.length === 0) {
            closeConflictPanel();
        } else {
            await renderConflictPanel();
        }
    } catch (resolveError) {
        // Show the failure and turn the buttons back on so the user can retry
        const status = document.getElementById('conflict-panel-status');
        if (status) status.textContent = `Couldn't finish this choice for ${conflict.fileId}: ${resolveError}`;
        choices.querySelectorAll('button').forEach(button => { button.disabled = false; });
    }
}

// Short notice: what happened, then "Saved:" with Mine and Other
function showDoneNotice(title: string, savedVersions: main.SavedVersion[]) {
    if (!doneNotice) return;
    doneNotice.replaceChildren();
    const check = document.createElement('div');
    check.className = 'conflict-done-icon';
    check.appendChild(createLucideIcon(Check, { size: 15 }));
    const text = document.createElement('div');
    text.className = 'conflict-done-text';
    text.appendChild(createTextElement('p', 'conflict-done-title', title));
    if (savedVersions.length > 0) {
        text.appendChild(createTextElement('p', 'conflict-muted conflict-small', 'Saved:'));
        const savedList = document.createElement('div');
        savedList.className = 'conflict-saved-list';
        for (const saved of savedVersions) {
            savedList.append(
                createTextElement('span', `conflict-saved-owner owner-${saved.owner}`, saved.owner === 'mine' ? 'Mine' : 'Other'),
                createTextElement('span', 'conflict-saved-path', saved.path),
            );
        }
        text.appendChild(savedList);
    }
    doneNotice.append(check, text);
    doneNotice.hidden = false;
    window.clearTimeout(doneNoticeTimer);
    doneNoticeTimer = window.setTimeout(() => { if (doneNotice) doneNotice.hidden = true; }, 6000);
}

async function loadDeviceNames(): Promise<Map<string, string>> {
    const deviceNames = new Map<string, string>();
    try {
        const coordinatorTimeout = new Promise<never>((_, reject) => {
            window.setTimeout(() => reject(new Error('timed out')), 1500);
        });
        const registeredDevices = await Promise.race([GetRegisteredDevices(), coordinatorTimeout]);
        for (const device of registeredDevices) {
            deviceNames.set(device.id, device.name);
        }
    } catch {
        // Fallback to truncated device IDs when coordinator lookup times out.
    }
    return deviceNames;
}

// This device's own name
async function loadThisDeviceName(): Promise<string> {
    try {
        const registration = await GetRegistrationStatus();
        return registration.deviceName ?? '';
    } catch {
        return '';
    }
}

function describeDevice(deviceID: string, deviceNames: Map<string, string>): string {
    if (!deviceID) return 'the other device';
    return deviceNames.get(deviceID) ?? `Device ${deviceID.slice(0, 8)}`;
}

// "notes.txt" becomes "notes (conflict copy).txt", the name Keep both uses
function copyName(fileName: string): string {
    const dot = fileName.lastIndexOf('.');
    return dot > 0 ? `${fileName.slice(0, dot)} (conflict copy)${fileName.slice(dot)}` : `${fileName} (conflict copy)`;
}

function formatSize(sizeBytes: number): string {
    if (sizeBytes < 1024) return `${sizeBytes} bytes`;
    if (sizeBytes < 1024 * 1024) return `${(sizeBytes / 1024).toFixed(1)} KB`;
    return `${(sizeBytes / (1024 * 1024)).toFixed(1)} MB`;
}

// Converts the UTC time saved in the database to local time
function formatTime(isoTime: string): string {
    const time = new Date(isoTime);
    return Number.isNaN(time.getTime()) ? isoTime : time.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

function createButton(label: string, className: string, onClick: () => void): HTMLButtonElement {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = className;
    button.textContent = label;
    button.addEventListener('click', onClick);
    return button;
}

function createTextElement(tagName: string, className: string, text: string): HTMLElement {
    const element = document.createElement(tagName);
    if (className) element.className = className;
    element.textContent = text;
    return element;
}

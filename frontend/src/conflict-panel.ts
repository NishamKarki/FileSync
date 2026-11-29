// Author: Santosh Tripathee
// Conflict panel for FileSync using native HTML <dialog> and Lucide icons.
// Shows conflicts found on this device, notifies on incoming conflicts, and
// lets the user pick Keep mine, Use incoming, or Keep both.
// The Go side is in conflictScreen.go, conflictActions.go, conflictLog.go, and conflictNotify.go.

import { GetConflicts, GetRegisteredDevices, ResolveConflict } from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { AlertTriangle, X, createLucideIcon } from './icons';

import './conflict-panel.css';

// These have to match the constants in conflictScreen.go,
// otherwise Go won't know which choice was clicked
const conflictChoices = [
    { choice: 'keep-mine', label: 'Keep mine' },
    { choice: 'use-incoming', label: 'Use incoming' },
    { choice: 'keep-both', label: 'Keep both' },
];

// Set up in setupConflictPanel below
let conflictsButton: HTMLButtonElement | null = null;
let conflictDialog: HTMLDialogElement | null = null;
let conflictNotification: HTMLDivElement | null = null;
let notificationTimer: number | undefined;

// main-window.ts calls this once, after the main window is on the screen
export function setupConflictPanel() {
    conflictsButton = document.querySelector<HTMLButtonElement>('#conflicts-button');
    conflictsButton?.addEventListener('click', () => { void openConflictPanel(); });

    conflictDialog = document.createElement('dialog');
    conflictDialog.id = 'conflict-dialog';
    conflictDialog.className = 'conflict-dialog';
    conflictDialog.setAttribute('aria-labelledby', 'conflict-panel-heading');
    conflictDialog.innerHTML = `
        <div class="conflict-panel-shell">
            <div class="conflict-panel-title">
                <div class="conflict-panel-heading-group">
                    <span id="conflict-dialog-icon" class="icon-slot-16"></span>
                    <h2 id="conflict-panel-heading">Synchronization Conflicts</h2>
                </div>
                <button id="conflict-panel-close" class="conflict-close-button" type="button" aria-label="Close conflicts dialog"></button>
            </div>
            <div class="conflict-panel-body">
                <p id="conflict-panel-status" role="status"></p>
                <div id="conflict-list"></div>
            </div>
        </div>`;
    document.body.appendChild(conflictDialog);

    conflictDialog.querySelector('#conflict-dialog-icon')?.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    conflictDialog.querySelector('#conflict-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));

    // Small toast notice in the corner, hidden until a conflict arrives
    conflictNotification = document.createElement('div');
    conflictNotification.className = 'conflict-notification';
    conflictNotification.setAttribute('role', 'alert');
    conflictNotification.hidden = true;
    conflictNotification.innerHTML = `
        <p id="conflict-notification-text"></p>
        <div>
            <button id="conflict-notification-review" type="button">Review conflict</button>
            <button id="conflict-notification-dismiss" type="button">Dismiss</button>
        </div>`;
    document.body.appendChild(conflictNotification);

    document.getElementById('conflict-panel-close')?.addEventListener('click', closeConflictPanel);
    document.getElementById('conflict-notification-review')?.addEventListener('click', () => {
        hideConflictNotification();
        void openConflictPanel();
    });
    document.getElementById('conflict-notification-dismiss')?.addEventListener('click', hideConflictNotification);

    // Clicking the ::backdrop closes the native dialog; Escape is handled natively by <dialog>
    conflictDialog.addEventListener('click', (clickEvent) => {
        if (clickEvent.target === conflictDialog) closeConflictPanel();
    });
    conflictDialog.addEventListener('close', () => {
        conflictsButton?.focus();
    });

    if ((window as { runtime?: unknown }).runtime) {
        EventsOn('conflict-detected', (fileName: string) => {
            showConflictNotification(fileName);
            void refreshConflictCount();
            if (conflictDialog?.open) void renderConflictList();
        });
    }

    if ((window as { go?: unknown }).go) {
        void refreshConflictCount();
    }
}

async function openConflictPanel() {
    if (!conflictDialog) return;
    if (!conflictDialog.open) {
        conflictDialog.showModal();
    }
    document.getElementById('conflict-panel-close')?.focus();
    await renderConflictList();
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

function showConflictNotification(fileName: string) {
    if (!conflictNotification) return;
    const notificationText = document.getElementById('conflict-notification-text');
    if (notificationText) {
        notificationText.textContent = `Conflict detected for ${fileName}. Both devices modified it before syncing.`;
    }
    conflictNotification.hidden = false;

    window.clearTimeout(notificationTimer);
    notificationTimer = window.setTimeout(hideConflictNotification, 15000);
}

function hideConflictNotification() {
    if (conflictNotification) conflictNotification.hidden = true;
}

function setPanelStatus(statusMessage: string, isError: boolean) {
    const panelStatus = document.getElementById('conflict-panel-status');
    if (!panelStatus) return;
    panelStatus.textContent = statusMessage;
    panelStatus.classList.toggle('conflict-status-error', isError);
}

async function renderConflictList() {
    const conflictList = document.getElementById('conflict-list');
    if (!conflictList) return;

    if (!(window as { go?: unknown }).go) {
        updateConflictsButton(0);
        conflictList.replaceChildren(createTextElement('p', 'conflict-empty', 'No conflicts are waiting for a decision.'));
        return;
    }

    let openConflicts: main.ConflictRecord[];
    try {
        openConflicts = await GetConflicts();
    } catch (conflictLoadingError) {
        conflictList.textContent = `Cannot load conflicts: ${conflictLoadingError}`;
        return;
    }
    updateConflictsButton(openConflicts.length);

    const deviceNames = await loadDeviceNames();
    conflictList.replaceChildren();
    if (openConflicts.length === 0) {
        conflictList.appendChild(createTextElement('p', 'conflict-empty', 'No conflicts are waiting for a decision.'));
        return;
    }
    for (const conflict of openConflicts) {
        conflictList.appendChild(buildConflictCard(conflict, deviceNames));
    }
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

function describeDevice(deviceID: string, deviceNames: Map<string, string>): string {
    if (!deviceID) return 'another device';
    return deviceNames.get(deviceID) ?? `device ${deviceID.slice(0, 8)}`;
}

function formatDetectedTime(detectedAt: string): string {
    const detectedTime = new Date(detectedAt);
    return Number.isNaN(detectedTime.getTime()) ? detectedAt : detectedTime.toLocaleString();
}

function createTextElement(tagName: string, className: string, text: string): HTMLElement {
    const element = document.createElement(tagName);
    if (className) element.className = className;
    element.textContent = text;
    return element;
}

function buildVersionCard(title: string, device: string, contentHash: string): HTMLElement {
    const versionCard = document.createElement('div');
    versionCard.className = 'conflict-version';
    versionCard.append(
        createTextElement('p', 'conflict-version-title', title),
        createTextElement('p', 'conflict-version-device', device),
        createTextElement('p', 'conflict-version-content', `Content ID: ${contentHash.slice(0, 8)}`),
    );
    return versionCard;
}

function buildConflictCard(conflict: main.ConflictRecord, deviceNames: Map<string, string>): HTMLElement {
    const conflictCard = document.createElement('section');
    conflictCard.className = 'conflict-card';

    const versionCards = document.createElement('div');
    versionCards.className = 'conflict-versions';
    versionCards.append(
        buildVersionCard('Your version', 'This device', conflict.localHash),
        buildVersionCard('Incoming version', `From ${describeDevice(conflict.senderDeviceId, deviceNames)}`, conflict.incomingHash),
    );

    const choiceButtons = document.createElement('div');
    choiceButtons.className = 'conflict-actions';
    for (const conflictChoice of conflictChoices) {
        const choiceButton = document.createElement('button');
        choiceButton.type = 'button';
        choiceButton.textContent = conflictChoice.label;
        choiceButton.addEventListener('click', () => {
            void resolveConflict(conflict, conflictChoice.choice, choiceButtons);
        });
        choiceButtons.appendChild(choiceButton);
    }

    conflictCard.append(
        createTextElement('p', 'conflict-label', 'Conflicting file'),
        createTextElement('h3', '', conflict.fileId),
        createTextElement('p', 'conflict-notice', 'This file was modified independently on both devices before syncing. FileSync preserved both versions.'),
        versionCards,
        createTextElement('p', 'conflict-detected-time', `Detected ${formatDetectedTime(conflict.detectedAt)}`),
        choiceButtons,
        createTextElement('p', 'conflict-choice-help', 'Nothing is deleted: Keep mine archives their version, Use incoming backs up yours first, and Keep both adds theirs as a separate file.'),
    );
    return conflictCard;
}

async function resolveConflict(conflict: main.ConflictRecord, choice: string, choiceButtons: HTMLElement) {
    choiceButtons.querySelectorAll('button').forEach(choiceButton => { choiceButton.disabled = true; });
    try {
        const resolution = await ResolveConflict(conflict.id, choice);
        setPanelStatus(resolution.message, false);
        await renderConflictList();
    } catch (conflictResolvingError) {
        setPanelStatus(`Could not resolve ${conflict.fileId}: ${conflictResolvingError}`, true);
        choiceButtons.querySelectorAll('button').forEach(choiceButton => { choiceButton.disabled = false; });
    }
}

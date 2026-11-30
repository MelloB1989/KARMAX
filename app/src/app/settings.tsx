import { useEffect, useState } from 'react';
import { useSafeAreaInsets } from 'react-native-safe-area-context';

import { KM } from '@/components/km/colors';
import { Field } from '@/components/km/field';
import { sendTestPing } from '@/lib/api';
import { useContactsStatus, useIntegrations, useSyncContactsNow } from '@/lib/hooks';
import {
  INTERVAL_CHOICES,
  readPermission,
  setIntervalMin,
  startLocationSharing,
  stopLocationSharing,
  useLocationState,
  type LocationPermission,
} from '@/lib/location';
import { usePushState } from '@/lib/notifications';
import { useSpeech } from '@/lib/speech';
import { isTypedCodeUrl, orderCandidates, parsePairLink, transportOf, type PairLink } from '@/lib/urls';
import { Pressable, ScrollView, Text, View } from '@/tw';
import { useConnection, type ConnStatus } from '@/stores/connection';

function statusLine(status: ConnStatus): { label: string; color: string } {
  switch (status) {
    case 'connected':
      return { label: 'online', color: KM.green };
    case 'connecting':
      return { label: 'connecting…', color: KM.amber };
    case 'error':
      return { label: 'offline', color: KM.red };
    case 'unpaired':
      return { label: 'not paired', color: KM.amber };
    default:
      return { label: '—', color: KM.muted };
  }
}

function intColor(status: string): string {
  switch (status) {
    case 'connected':
    case 'available':
    case 'registered':
    case 'online':
    case 'configured':
      return KM.green;
    case 'disconnected':
      return KM.amber;
    case 'missing':
    case 'offline':
      return KM.red;
    default:
      return KM.muted;
  }
}

// ago renders an ISO time as "3m ago"; '—' when there is none.
function ago(iso: string | null | undefined): string {
  if (!iso) return '—';
  const s = Math.max(0, Math.round((Date.now() - Date.parse(iso)) / 1000));
  if (Number.isNaN(s)) return '—';
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.round(s / 60)}m ago`;
  if (s < 86400) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

function permissionLine(p: LocationPermission): { label: string; color: string } {
  switch (p) {
    case 'always':
      return { label: 'always (background)', color: KM.green };
    case 'foreground-only':
      return { label: 'while using only — needs "Always"', color: KM.amber };
    case 'denied':
      return { label: 'denied — allow it in Settings', color: KM.red };
    case 'undetermined':
      return { label: 'not asked yet', color: KM.muted };
    default:
      return { label: '—', color: KM.muted };
  }
}

function Row({ label, value, color }: { label: string; value: string; color?: string }) {
  return (
    <View className="flex-row items-center gap-2">
      <Text className="w-24 font-mono text-[11px] uppercase text-km-muted">{label}</Text>
      <Text selectable className="flex-1 font-mono text-xs" style={{ color: color ?? KM.text }} numberOfLines={2}>
        {value}
      </Text>
    </View>
  );
}

function Button({ label, onPress, disabled, primary }: { label: string; onPress: () => void; disabled?: boolean; primary?: boolean }) {
  return (
    <Pressable
      onPress={onPress}
      disabled={disabled}
      className={primary ? 'items-center rounded-md py-3' : 'items-center rounded-md border border-km-line py-3'}
      style={{ borderCurve: 'continuous', ...(primary ? { backgroundColor: KM.amber } : {}), opacity: disabled ? 0.5 : 1 }}>
      <Text className="font-mono-bold text-[13px]" style={{ color: primary ? KM.ink : KM.text }}>
        {label}
      </Text>
    </Pressable>
  );
}

function LocationSection() {
  const loc = useLocationState();
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    void readPermission().then((permission) => useLocationState.getState().patch({ permission }));
  }, []);
  const perm = permissionLine(loc.permission);
  const p = loc.lastSentPoint;

  const toggle = async () => {
    setBusy(true);
    try {
      if (loc.enabled) await stopLocationSharing();
      else await startLocationSharing();
    } catch (e) {
      useLocationState.getState().patch({ error: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  return (
    <View className="gap-2">
      <Text className="font-mono text-xs uppercase text-km-muted">location</Text>
      <View className="gap-2.5 rounded-md border border-km-line bg-km-panel p-3" style={{ borderCurve: 'continuous' }}>
        <Text className="font-mono text-[11px] leading-4 text-km-muted">
          Shared only with your own KARMAX server: a point when you move a fair way, and at least every{' '}
          {loc.intervalMin} minutes while you are moving. Nothing while you stay put.
        </Text>
        <Row label="permission" value={perm.label} color={perm.color} />
        <Row label="sharing" value={loc.enabled ? 'on' : 'off'} color={loc.enabled ? KM.green : KM.muted} />
        <Row
          label="last sent"
          value={p ? `${ago(loc.lastSentAt)} · ${p.lat.toFixed(4)}, ${p.lon.toFixed(4)} ±${Math.round(p.accuracy_m)}m` : '—'}
        />
        <Row label="queued" value={loc.queued ? `${loc.queued} point(s) waiting for a connection` : 'none'} />
        <View className="flex-row gap-2">
          {INTERVAL_CHOICES.map((m) => (
            <Pressable
              key={m}
              onPress={() => void setIntervalMin(m)}
              className="flex-1 items-center rounded-md border border-km-line py-2"
              style={{ borderCurve: 'continuous', backgroundColor: loc.intervalMin === m ? KM.amber : 'transparent' }}>
              <Text className="font-mono-bold text-[11px]" style={{ color: loc.intervalMin === m ? KM.ink : KM.muted }}>
                {`${m}m`}
              </Text>
            </Pressable>
          ))}
        </View>
        <Button label={busy ? '…' : loc.enabled ? 'stop sharing location' : 'share location'} onPress={toggle} disabled={busy} primary={!loc.enabled} />
        {loc.error ? <Text className="font-mono text-[11px] text-km-red">{loc.error}</Text> : null}
      </View>
    </View>
  );
}

function PushSection() {
  const push = usePushState();
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  const [result, setResult] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const color = push.status === 'registered' ? KM.green : push.status === 'unknown' ? KM.muted : KM.red;

  const ping = async () => {
    if (!baseUrl) return;
    setBusy(true);
    try {
      const n = await sendTestPing(baseUrl, token);
      setResult({ ok: true, text: `✓ sent to ${n} token(s) — it should arrive in a few seconds` });
    } catch (e) {
      setResult({ ok: false, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  return (
    <View className="gap-2">
      <Text className="font-mono text-xs uppercase text-km-muted">push</Text>
      <View className="gap-2.5 rounded-md border border-km-line bg-km-panel p-3" style={{ borderCurve: 'continuous' }}>
        <Row label="state" value={push.status} color={color} />
        {push.detail ? <Row label="detail" value={push.detail} /> : null}
        <Row label="registered" value={ago(push.at)} />
        <Button label={busy ? 'sending…' : 'send test ping'} onPress={ping} disabled={busy || !connected} />
        {result ? (
          <Text className="font-mono text-[11px]" style={{ color: result.ok ? KM.green : KM.red }}>
            {result.text}
          </Text>
        ) : null}
      </View>
    </View>
  );
}

export default function ConfigScreen() {
  const insets = useSafeAreaInsets();
  const {
    baseUrl,
    urls,
    token,
    status,
    agent,
    deviceName,
    lastSyncAt,
    lastError,
    chat,
    privateOnly,
    pendingPair,
    dismissPair,
    pair,
    addUrl,
    unpair,
    detect,
  } = useConnection();
  const [pairInput, setPairInput] = useState('');
  const [urlInput, setUrlInput] = useState('');
  const [busy, setBusy] = useState(false);
  const [pairError, setPairError] = useState<string | null>(null);
  const s = statusLine(status);
  const integrations = useIntegrations();
  const contactsStatus = useContactsStatus();
  const syncNow = useSyncContactsNow();
  const autoSpeak = useSpeech((s) => s.autoSpeak);
  const setAutoSpeak = useSpeech((s) => s.setAutoSpeak);

  const paired = token.startsWith('kmxs:');
  // What would be paired with: the link the app was opened with, or what was
  // pasted or typed here. Nothing happens until "pair with these" is tapped.
  const typed = parsePairLink(pairInput);
  const candidate: PairLink | null =
    pendingPair ?? (typed ? { ...typed, urls: [...typed.urls, ...(urlInput.trim() ? [urlInput.trim()] : [])] } : null);
  const candidateHosts = candidate
    ? candidate.kind === 'code'
      ? orderCandidates(candidate.urls).filter(isTypedCodeUrl)
      : orderCandidates(candidate.urls)
    : [];

  const onPair = async () => {
    if (!candidate) {
      setPairError('Paste the link or type the code `karmax device pair` printed.');
      return;
    }
    setBusy(true);
    setPairError(null);
    try {
      await pair(candidate);
      setPairInput('');
      setUrlInput('');
    } catch (e) {
      setPairError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <ScrollView
      className="flex-1 bg-km-ink"
      contentContainerStyle={{ padding: 20, gap: 24, paddingBottom: insets.bottom + 24 }}
      contentInsetAdjustmentBehavior="automatic">
      <View className="gap-1">
        <Text className="font-display text-2xl text-km-amber">config</Text>
        <Text className="font-mono text-xs text-km-muted">
          link to the karmax daemon over wifi or tailscale.
        </Text>
      </View>

      <View className="gap-2">
        <Text className="font-mono text-xs uppercase text-km-muted">status</Text>
        <View
          className="gap-1.5 rounded-md border border-km-line bg-km-panel p-4"
          style={{ borderCurve: 'continuous' }}>
          <View className="flex-row items-center gap-2">
            <View style={{ width: 7, height: 7, borderRadius: 4, backgroundColor: s.color }} />
            <Text className="font-mono-medium text-[13px] text-km-text">{s.label}</Text>
            {agent ? <Text className="font-mono text-xs text-km-muted">{`· ${agent}`}</Text> : null}
          </View>
          <Row label="via" value={baseUrl ?? '—'} />
          {baseUrl ? (
            <Row
              label="transport"
              value={transportOf(baseUrl).label}
              color={transportOf(baseUrl).private ? KM.green : KM.red}
            />
          ) : null}
          <Row label="this phone" value={paired ? (deviceName ?? 'paired') : token === 'open' ? 'open daemon (no auth)' : 'not paired'} />
          <Row label="last sync" value={ago(lastSyncAt)} />
          {paired ? (
            <Row
              label="daemon"
              value={privateOnly ? 'answers only over the tailnet or https' : 'also answers over LAN http (readable on the network)'}
              color={privateOnly ? KM.green : KM.amber}
            />
          ) : null}
          {lastError ? <Row label="problem" value={lastError} color={KM.red} /> : null}
        </View>
        <Button label="reconnect" onPress={() => void detect()} />
      </View>

      <View className="gap-3">
        <Text className="font-mono text-xs uppercase text-km-muted">{paired ? 'pairing' : 'pair this phone'}</Text>
        {paired ? (
          <>
            {pendingPair ? (
              <View className="gap-2 rounded-md border border-km-line bg-km-panel p-3" style={{ borderCurve: 'continuous' }}>
                <Text className="font-mono text-[12px] leading-4 text-km-amber">
                  A pairing link was opened, but this phone is already paired. Unpair it first if you really mean to
                  pair it with something else.
                </Text>
                <Button label="ignore the link" onPress={dismissPair} />
              </View>
            ) : null}
            <Text className="font-mono text-[11px] leading-4 text-km-muted">
              {chat
                ? 'This phone signs every request with its own key, never sends a token, and believes only answers your KARMAX signed. It can chat with KARMAX, and a chat acts with your authority — the agent can use every tool it has. If the phone is lost, run `karmax device revoke` at once.'
                : 'Chat from phones is off: this phone shares location and gets notifications and approvals.'}
            </Text>
            <Button label="unpair this phone" onPress={() => void unpair()} />
          </>
        ) : (
          <>
            <Text className="font-mono text-[11px] leading-4 text-km-muted">
              On the computer running KARMAX, run `karmax device pair` and scan the QR code with the camera — or
              paste its link or type its code here.
            </Text>
            {!pendingPair ? (
              <>
                <Field label="pairing code or link" value={pairInput} onChangeText={setPairInput} placeholder="ABC-DEF-GHJ" />
                <Field
                  label="address (for a typed code: https)"
                  value={urlInput}
                  onChangeText={setUrlInput}
                  placeholder="https://<host>.<tailnet>.ts.net"
                />
              </>
            ) : null}
            {candidate ? (
              <View className="gap-2 rounded-md border border-km-line bg-km-panel p-3" style={{ borderCurve: 'continuous' }}>
                <Text className="font-mono text-[12px] text-km-text">Pair this phone with the KARMAX at:</Text>
                {candidate.kind === 'code' && candidateHosts.length === 0 ? (
                  <Text className="font-mono text-[11px] leading-4 text-km-red">
                    A typed code goes only to an https address (tailscale serve). Add one above, or scan the QR
                    code instead.
                  </Text>
                ) : null}
                {candidateHosts.map((h) => (
                  <Text key={h} selectable className="font-mono text-xs text-km-amber">
                    {h}
                  </Text>
                ))}
                <Text className="font-mono text-[11px] leading-4 text-km-muted">
                  Only if these are your own machine. Whatever this pairs with gets your chats, contacts and location.
                </Text>
                <Button
                  label={busy ? 'pairing…' : 'pair with these'}
                  onPress={onPair}
                  disabled={busy || candidateHosts.length === 0}
                  primary
                />
                {pendingPair ? <Button label="cancel" onPress={dismissPair} disabled={busy} /> : null}
              </View>
            ) : null}
            {pairError ? <Text className="font-mono text-[11px] text-km-red">{pairError}</Text> : null}
          </>
        )}
      </View>

      <LocationSection />
      <PushSection />

      <View className="gap-2">
        <Text className="font-mono text-xs uppercase text-km-muted">integrations</Text>
        <View
          className="gap-2.5 rounded-md border border-km-line bg-km-panel p-3"
          style={{ borderCurve: 'continuous' }}>
          {(integrations.data ?? []).length === 0 ? (
            <Text className="font-mono text-xs text-km-muted">
              {integrations.isLoading ? 'checking…' : 'unavailable'}
            </Text>
          ) : (
            (integrations.data ?? []).map((it) => (
              <View key={it.id} className="flex-row items-center gap-2">
                <View style={{ width: 7, height: 7, borderRadius: 4, backgroundColor: intColor(it.status) }} />
                <Text className="font-mono-medium text-[12px] text-km-text">{it.name}</Text>
                <Text className="flex-1 text-right font-mono text-[11px] text-km-muted" numberOfLines={1}>
                  {it.detail || it.status}
                </Text>
              </View>
            ))
          )}
        </View>
      </View>

      <View className="gap-2">
        <Text className="font-mono text-xs uppercase text-km-muted">contacts</Text>
        <View
          className="gap-2.5 rounded-md border border-km-line bg-km-panel p-3"
          style={{ borderCurve: 'continuous' }}>
          <Text className="font-mono text-[12px] leading-4 text-km-muted">
            {contactsStatus.data != null
              ? `${contactsStatus.data} contacts linked — WhatsApp people show up by name.`
              : 'Link your contacts so WhatsApp numbers resolve to saved names.'}
          </Text>
          <Pressable
            onPress={() => syncNow.mutate()}
            disabled={syncNow.isPending}
            className="items-center rounded-md px-3 py-2.5"
            style={{ borderCurve: 'continuous', backgroundColor: KM.amber }}>
            <Text className="font-mono-bold text-[13px]" style={{ color: KM.ink }}>
              {syncNow.isPending ? 'syncing…' : 'sync contacts'}
            </Text>
          </Pressable>
          {syncNow.isSuccess ? (
            <Text className="font-mono text-[11px] text-km-green">
              {`✓ synced ${syncNow.data?.synced ?? 0} contacts`}
            </Text>
          ) : null}
          {syncNow.isError ? (
            <Text className="font-mono text-[11px] text-km-red">
              {(syncNow.error as Error)?.message ?? 'sync failed'}
            </Text>
          ) : null}
        </View>
      </View>

      <View className="gap-2">
        <Text className="font-mono text-xs uppercase text-km-muted">voice</Text>
        <Pressable
          onPress={() => setAutoSpeak(!autoSpeak)}
          className="flex-row items-center justify-between rounded-md border border-km-line bg-km-panel p-4"
          style={{ borderCurve: 'continuous' }}>
          <View className="flex-1 gap-1 pr-3">
            <Text className="font-mono-medium text-[13px] text-km-text">speak replies aloud</Text>
            <Text className="font-mono text-[11px] leading-4 text-km-muted">
              read karmax&apos;s answers with text-to-speech as they arrive. You can also tap 🔊 on any
              message or notification.
            </Text>
          </View>
          <View
            className="rounded-full px-2.5 py-1"
            style={{ borderCurve: 'continuous', backgroundColor: autoSpeak ? KM.amber : KM.line }}>
            <Text className="font-mono-bold text-[11px]" style={{ color: autoSpeak ? KM.ink : KM.muted }}>
              {autoSpeak ? 'ON' : 'OFF'}
            </Text>
          </View>
        </Pressable>
      </View>

      <View className="gap-2">
        <Text className="font-mono text-xs uppercase text-km-muted">addresses (tried in order)</Text>
        {urls.map((addr) => (
          <View
            key={addr}
            className="flex-row items-center gap-2 rounded-md border border-km-line bg-km-panel px-3 py-3"
            style={{ borderCurve: 'continuous' }}>
            <View
              style={{ width: 7, height: 7, borderRadius: 4, backgroundColor: addr === baseUrl ? KM.green : KM.line }}
            />
            <Text selectable className="flex-1 font-mono text-xs text-km-text">
              {addr}
            </Text>
          </View>
        ))}
        {paired ? (
          <>
            <Field label="add an address" value={urlInput} onChangeText={setUrlInput} placeholder="https://<host>.<tailnet>.ts.net" />
            <Button
              label="add & connect"
              onPress={() => {
                if (urlInput.trim()) void addUrl(urlInput.trim()).then(() => setUrlInput(''));
              }}
            />
          </>
        ) : null}
      </View>
    </ScrollView>
  );
}

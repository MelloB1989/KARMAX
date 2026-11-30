import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import * as Notifications from 'expo-notifications';
import { useEffect, useRef } from 'react';
import { Platform } from 'react-native';

import {
  decideProposal,
  fetchActivity,
  fetchDeviceActions,
  fetchIntegrations,
  fetchMemoryEntries,
  fetchMemoryTree,
  fetchMessages,
  fetchProfile,
  fetchProposals,
  fetchNotifications,
  markNotificationRead,
  markAllNotificationsRead,
  forgetMemoryEntry,
  registerPushToken,
  runJob,
  saveProfile,
  sendChat,
  resetConversation,
  fetchCleanupQuestion,
  submitCleanupAnswer,
  fetchMemoryGraph,
  rebuildMemoryGraph,
  syncContacts,
  fetchContactsCount,
} from '@/lib/api';
import { getAllContacts } from '@/lib/contacts';
import { syncDeviceActions } from '@/lib/device-sync';
import { registerForPushAsync, usePushState } from '@/lib/notifications';
import { useConnection } from '@/stores/connection';

export function useMessages() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const status = useConnection((s) => s.status);

  return useQuery({
    queryKey: ['messages', baseUrl],
    queryFn: () => fetchMessages(baseUrl as string, token),
    enabled: status === 'connected' && !!baseUrl && !!token,
    refetchInterval: 15_000,
  });
}

export function useSendMessage() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (message: string) => sendChat(baseUrl as string, token, message),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['messages', baseUrl] }),
  });
}

export function useResetConversation() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: () => resetConversation(baseUrl as string, token),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['messages', baseUrl] }),
  });
}

// useContactsStatus reports how many contacts KARMAX has synced.
export function useContactsStatus() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['contacts-status', baseUrl],
    queryFn: () => fetchContactsCount(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
  });
}

// useSyncContactsNow reads the phone directory and uploads it on demand.
export function useSyncContactsNow() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const contacts = await getAllContacts();
      return syncContacts(baseUrl as string, token, contacts);
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['contacts-status', baseUrl] }),
  });
}

// useContactSync uploads the phone's contact directory to KARMAX once per
// session so it can resolve WhatsApp numbers to saved names.
export function useContactSync() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  const done = useRef(false);
  useEffect(() => {
    if (!connected || !baseUrl || !token || done.current) return;
    done.current = true;
    (async () => {
      try {
        const contacts = await getAllContacts();
        if (contacts.length) await syncContacts(baseUrl, token, contacts);
      } catch {
        done.current = false; // allow a retry next time
      }
    })();
  }, [connected, baseUrl, token]);
}

export function useMemoryGraph() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['memory-graph', baseUrl],
    queryFn: () => fetchMemoryGraph(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
    staleTime: 60_000,
  });
}

export function useRebuildGraph() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => rebuildMemoryGraph(baseUrl as string, token),
    onSuccess: (data) => queryClient.setQueryData(['memory-graph', baseUrl], data),
  });
}

export function useCleanupQuestion() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  return useMutation({ mutationFn: () => fetchCleanupQuestion(baseUrl as string, token) });
}

export function useCleanupAnswer() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: { memory_id: string; memory: string; question: string; answer: string }) =>
      submitCleanupAnswer(baseUrl as string, token, body),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['memory-entries', baseUrl] });
      queryClient.invalidateQueries({ queryKey: ['memory-tree', baseUrl] });
    },
  });
}

export function useDeviceActions(status = '') {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['device-actions', status, baseUrl],
    queryFn: () => fetchDeviceActions(baseUrl as string, token, status),
    enabled: connected && !!baseUrl && !!token,
    refetchInterval: 15_000,
  });
}

// useProcessDeviceActions polls for pending on-device actions and performs them
// locally (EventKit calendar/reminders), reporting each result back to KARMAX.
// useProcessDeviceActions works through the actions KARMAX queued for this
// phone while the app is open. The daemon expires stale ones and hands them
// over oldest first, a capped batch per sync (see device-sync.ts).
export function useProcessDeviceActions() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  const busy = useRef(false);

  useEffect(() => {
    if (!connected || !baseUrl || !token) return;

    const tick = async () => {
      if (busy.current) return;
      busy.current = true;
      try {
        await syncDeviceActions(baseUrl, token);
        await useConnection.getState().markSynced();
      } catch {
        // ignore; retry next tick
      } finally {
        busy.current = false;
      }
    };

    tick();
    const interval = setInterval(tick, 20_000);
    return () => clearInterval(interval);
  }, [connected, baseUrl, token]);
}

export function useIntegrations() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['integrations', baseUrl],
    queryFn: () => fetchIntegrations(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
    refetchInterval: 30_000,
  });
}

export function useActivity() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['activity', baseUrl],
    queryFn: () => fetchActivity(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
    refetchInterval: 8_000,
  });
}

export function useRunJob() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => runJob(baseUrl as string, token, id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['activity'] }),
  });
}

export function useMemoryEntries(q = '') {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['memory-entries', q, baseUrl],
    queryFn: () => fetchMemoryEntries(baseUrl as string, token, q),
    enabled: connected && !!baseUrl && !!token,
  });
}

export function useMemoryTree() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['memory-tree', baseUrl],
    queryFn: () => fetchMemoryTree(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
  });
}

export function useForgetEntry() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => forgetMemoryEntry(baseUrl as string, token, id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['memory-entries'] });
      queryClient.invalidateQueries({ queryKey: ['memory-tree'] });
    },
  });
}

export function useProfile() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');
  return useQuery({
    queryKey: ['profile', baseUrl],
    queryFn: () => fetchProfile(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
  });
}

export function useSaveProfile() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (content: string) => saveProfile(baseUrl as string, token, content),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['profile'] }),
  });
}

export function useProposals(status = 'pending') {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');

  return useQuery({
    queryKey: ['proposals', status, baseUrl],
    queryFn: () => fetchProposals(baseUrl as string, token, status),
    enabled: connected && !!baseUrl && !!token,
    refetchInterval: 12_000,
  });
}

export function useDecideProposal() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (args: { id: string; decision: 'approve' | 'reject'; edit?: string; note?: string }) =>
      decideProposal(baseUrl as string, token, args.id, args.decision, args.edit, args.note),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['proposals'] });
      queryClient.invalidateQueries({ queryKey: ['messages'] });
    },
  });
}

export function useNotifications() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const connected = useConnection((s) => s.status === 'connected');

  return useQuery({
    queryKey: ['notifications', baseUrl],
    queryFn: () => fetchNotifications(baseUrl as string, token),
    enabled: connected && !!baseUrl && !!token,
    refetchInterval: 15_000,
  });
}

export function useMarkNotificationRead() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (id: string) => markNotificationRead(baseUrl as string, token, id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['notifications'] }),
  });
}

export function useMarkAllNotificationsRead() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: () => markAllNotificationsRead(baseUrl as string, token),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['notifications'] }),
  });
}

// usePushRegistration obtains the Expo push token once connected and registers
// it with KARMAX so the agent can proactively push to this device. No-ops in
// Expo Go / on a simulator (token unavailable) and retries when inputs change.
// usePushRegistration registers this phone's push token with the daemon on
// every launch (and every reconnect to a different address), and again
// whenever the OS hands the app a new token — a token the daemon last saw
// months ago is how pushes silently stopped arriving.
export function usePushRegistration() {
  const baseUrl = useConnection((s) => s.baseUrl);
  const token = useConnection((s) => s.token);
  const status = useConnection((s) => s.status);

  useEffect(() => {
    if (status !== 'connected' || !baseUrl || !token) return;
    let cancelled = false;
    const send = async (expoPushToken: string) => {
      try {
        await registerPushToken(baseUrl, token, expoPushToken, Platform.OS);
        if (!cancelled) usePushState.getState().set('registered', `…${expoPushToken.slice(-10)}`);
      } catch (e) {
        if (!cancelled) usePushState.getState().set('error', (e as Error)?.message ?? 'registration failed');
      }
    };
    void registerForPushAsync().then((t) => {
      if (t && !cancelled) void send(t);
    });
    // The OS rotates push tokens now and then; the new one arrives here.
    // Its data is the native token, so ask for the Expo token again.
    const sub = Notifications.addPushTokenListener(() => {
      void registerForPushAsync().then((t) => {
        if (t && !cancelled) void send(t);
      });
    });
    return () => {
      cancelled = true;
      sub.remove();
    };
  }, [status, baseUrl, token]);
}

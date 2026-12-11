import { useCallback, useEffect, useRef, useState } from 'react';
import { View } from 'react-native';

import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Badge, Input } from '@/components/ui/input';
import { Text } from '@/components/ui/text';
import {
  formatAmount,
  getAccount,
  getCollectRequests,
  respondCollect,
  type Account,
  type CollectRequest,
} from '@/lib/checkout';

const POLL_MS = 4000;

// shortcut: the PIN lives in component state while signed in and is never stored;
// replace with a device-bound token before this talks to anything real.
export function AccountPanel() {
  const [vpa, setVpa] = useState('sandy@sandypay');
  const [pin, setPin] = useState('');
  const [account, setAccount] = useState<Account | null>(null);
  const [requests, setRequests] = useState<CollectRequest[]>([]);
  const [alert, setAlert] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState<string | null>(null);
  const seen = useRef<Set<string>>(new Set());

  const refresh = useCallback(async (v: string, p: string) => {
    const [acc, reqs] = await Promise.all([getAccount(v, p), getCollectRequests(v, p)]);
    setAccount(acc);
    setRequests(reqs);
    const fresh = reqs.filter((r) => !seen.current.has(r.payment_id));
    if (seen.current.size > 0 && fresh.length > 0) {
      setAlert(`New request from ${fresh[0].merchant}: ${formatAmount(fresh[0].amount_minor)}`);
    }
    fresh.forEach((r) => seen.current.add(r.payment_id));
  }, []);

  // Poll while signed in. shortcut: polling, not push; real push needs expo-notifications in a dev build.
  useEffect(() => {
    if (!account) return;
    const timer = setInterval(() => refresh(account.vpa, pin).catch(() => {}), POLL_MS);
    return () => clearInterval(timer);
  }, [account, pin, refresh]);

  async function signIn() {
    setError('');
    seen.current = new Set(['__signed_in__']); // non-empty so later arrivals trigger the alert
    try {
      await refresh(vpa.trim().toLowerCase(), pin);
    } catch (e) {
      setAccount(null);
      setError(e instanceof Error ? e.message : 'Could not sign in');
    }
  }

  async function answer(r: CollectRequest, approve: boolean) {
    if (!account) return;
    setBusy(r.payment_id);
    setError('');
    try {
      const p = await respondCollect(r.payment_id, account.vpa, pin, approve);
      setAlert(approve ? (p.status === 'succeeded' ? `Paid ${formatAmount(r.amount_minor)} to ${r.merchant}` : `Payment ${p.status}`) : `Declined ${r.merchant}`);
      await refresh(account.vpa, pin);
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Could not respond');
    } finally {
      setBusy(null);
    }
  }

  if (!account) {
    return (
      <Card>
        <CardHeader>
          <CardTitle>My bank account</CardTitle>
          <CardDescription>Seeded demo: sandy@sandypay, PIN 1234</CardDescription>
        </CardHeader>
        <CardContent className="gap-3">
          <Input value={vpa} onChangeText={setVpa} autoCapitalize="none" autoCorrect={false} accessibilityLabel="UPI VPA" />
          <Input value={pin} onChangeText={setPin} secureTextEntry keyboardType="number-pad" placeholder="UPI PIN" accessibilityLabel="UPI PIN" />
          <Button variant="secondary" onPress={signIn}>Open account</Button>
          {error ? <Text className="text-sm text-red-600">{error}</Text> : null}
        </CardContent>
      </Card>
    );
  }

  return (
    <View className="gap-5">
      {alert ? (
        <View className="flex-row items-center justify-between rounded-xl bg-zinc-900 px-4 py-3">
          <Text className="flex-1 text-white">{alert}</Text>
          <Button size="sm" variant="ghost" onPress={() => setAlert('')}>
            <Text className="text-zinc-300">Dismiss</Text>
          </Button>
        </View>
      ) : null}

      <Card>
        <CardHeader>
          <CardDescription>{account.holder_name} · {account.vpa}</CardDescription>
          <CardTitle className="text-3xl">{formatAmount(account.balance_minor)}</CardTitle>
        </CardHeader>
        <CardContent>
          <Button variant="outline" size="sm" onPress={() => { setAccount(null); setPin(''); setRequests([]); }}>Sign out</Button>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Payment requests</CardTitle>
          <CardDescription>Merchants asking you to pay. Nothing moves until you approve.</CardDescription>
        </CardHeader>
        <CardContent className="gap-3">
          {requests.length === 0 ? <Text className="text-zinc-500">No pending requests</Text> : null}
          {requests.map((r) => (
            <View key={r.payment_id} className="gap-2 rounded-lg border border-zinc-200 p-3 dark:border-zinc-800">
              <View className="flex-row items-center justify-between">
                <Text className="font-semibold">{r.merchant}</Text>
                <Text className="text-lg font-semibold">{formatAmount(r.amount_minor)}</Text>
              </View>
              <Text className="text-zinc-500">{r.receipt} · expires {new Date(r.expires_at).toLocaleTimeString()}</Text>
              <View className="flex-row gap-2">
                <Button className="flex-1" disabled={busy !== null} onPress={() => answer(r, true)}>
                  {busy === r.payment_id ? 'Working…' : 'Approve'}
                </Button>
                <Button className="flex-1" variant="outline" disabled={busy !== null} onPress={() => answer(r, false)}>Decline</Button>
              </View>
            </View>
          ))}
          {error ? <Text className="text-sm text-red-600">{error}</Text> : null}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Recent activity</CardTitle>
        </CardHeader>
        <CardContent className="gap-2">
          {(account.transactions ?? []).length === 0 ? <Text className="text-zinc-500">No transactions yet</Text> : null}
          {(account.transactions ?? []).map((t) => (
            <View key={t.reference + t.kind} className="flex-row items-center justify-between">
              <View>
                <Badge>{t.kind === 'debit' ? 'paid' : 'refund'}</Badge>
                <Text className="mt-1 text-xs text-zinc-500">{new Date(t.created_at).toLocaleString()}</Text>
              </View>
              <Text className={t.kind === 'debit' ? 'font-semibold' : 'font-semibold text-green-700'}>
                {t.kind === 'debit' ? '−' : '+'}{formatAmount(t.amount_minor)}
              </Text>
            </View>
          ))}
        </CardContent>
      </Card>
    </View>
  );
}
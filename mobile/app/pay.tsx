import { useEffect, useRef, useState } from 'react';
import { ActivityIndicator, ScrollView, View } from 'react-native';
import { router, useLocalSearchParams } from 'expo-router';
import { SafeAreaView } from 'react-native-safe-area-context';

import { Badge } from '@/components/ui/input';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input, Label } from '@/components/ui/input';
import { Text } from '@/components/ui/text';
import {
  formatAmount,
  getCheckout,
  newAttemptId,
  payCheckout,
  type CheckoutSession,
  type Payment,
} from '@/lib/checkout';

export default function PayScreen() {
  const { session: sessionId } = useLocalSearchParams<{ session: string }>();
  const [session, setSession] = useState<CheckoutSession | null>(null);
  const [vpa, setVpa] = useState('sandy@sandypay');
  const [pin, setPin] = useState('');
  const [payment, setPayment] = useState<Payment | null>(null);
  const [loading, setLoading] = useState(true);
  const [paying, setPaying] = useState(false);
  const [error, setError] = useState('');
  const attemptId = useRef(newAttemptId());

  useEffect(() => {
    if (!sessionId) return;
    getCheckout(sessionId)
      .then(setSession)
      .catch((e) => setError(e.message))
      .finally(() => setLoading(false));
  }, [sessionId]);

  useEffect(() => {
    if (!sessionId || !payment || (payment.status !== 'pending' && payment.status !== 'processing')) return;
    const timer = setInterval(async () => {
      try {
        const latest = await getCheckout(sessionId);
        setSession(latest);
        if (latest.payment_status === 'succeeded' || latest.payment_status === 'failed') {
          setPayment((current) =>
            current
              ? { ...current, status: latest.payment_status as Payment['status'], failure_reason: latest.failure_reason }
              : current,
          );
        }
      } catch {
        // Keep the payment pending; the next poll can recover.
      }
    }, 1500);
    return () => clearInterval(timer);
  }, [sessionId, payment]);

  async function pay() {
    if (!sessionId) return;
    setPaying(true);
    setError('');
    try {
      const result = await payCheckout(sessionId, { attemptId: attemptId.current, vpa, pin });
      setPayment(result);
      setSession(await getCheckout(sessionId));
      if (result.status === 'failed') attemptId.current = newAttemptId();
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Payment failed');
    } finally {
      setPaying(false);
    }
  }

  if (loading) {
    return <View className="flex-1 items-center justify-center bg-zinc-50 dark:bg-zinc-950"><ActivityIndicator /></View>;
  }

  if (!session) {
    return (
      <SafeAreaView className="flex-1 bg-zinc-50 p-5 dark:bg-zinc-950">
        <Text className="text-red-600">{error || 'Checkout not found'}</Text>
        <Button className="mt-4" variant="outline" onPress={() => router.replace('/')}>Back home</Button>
      </SafeAreaView>
    );
  }

  const succeeded = payment?.status === 'succeeded' || session.payment_status === 'succeeded';
  const failed = payment?.status === 'failed' || session.payment_status === 'failed';

  return (
    <SafeAreaView className="flex-1 bg-zinc-50 dark:bg-zinc-950" edges={['bottom']}>
      <ScrollView contentContainerClassName="gap-5 p-5">
        <Card>
          <CardHeader>
            <Badge>{session.status}</Badge>
            <CardTitle className="mt-2 text-3xl">{formatAmount(session.amount_minor)}</CardTitle>
            <CardDescription>Receipt {session.receipt}</CardDescription>
          </CardHeader>
        </Card>

        {succeeded ? (
          <Card>
            <CardHeader>
              <CardTitle className="text-green-700">Payment successful</CardTitle>
              <CardDescription>Payment ID: {payment?.id ?? session.payment_id}</CardDescription>
            </CardHeader>
            <CardContent>
              <Button onPress={() => router.replace('/')}>Done</Button>
            </CardContent>
          </Card>
        ) : (
          <Card>
            <CardHeader>
              <CardTitle>Pay with UPI</CardTitle>
              <CardDescription>Use a sandbox VPA. No real money moves.</CardDescription>
            </CardHeader>
            <CardContent className="gap-4">
              <View className="gap-2">
                <Label>UPI VPA</Label>
                <Input value={vpa} onChangeText={setVpa} autoCapitalize="none" autoCorrect={false} />
              </View>
              <View className="gap-2">
                <Label>UPI PIN</Label>
                <Input value={pin} onChangeText={setPin} secureTextEntry keyboardType="number-pad" placeholder="1234 for sandy@sandypay" />
              </View>
              {failed ? <Text className="text-red-600">Payment failed: {payment?.failure_reason ?? session.failure_reason}</Text> : null}
              {error ? <Text className="text-red-600">{error}</Text> : null}
              {payment?.status === 'pending' || payment?.status === 'processing' ? (
                <View className="flex-row items-center gap-2">
                  <ActivityIndicator />
                  <Text className="text-zinc-500">Waiting for bank confirmation…</Text>
                </View>
              ) : null}
              <Button onPress={pay} disabled={paying || session.status !== 'open'}>
                {paying ? 'Processing…' : `Pay ${formatAmount(session.amount_minor)}`}
              </Button>
            </CardContent>
          </Card>
        )}
      </ScrollView>
    </SafeAreaView>
  );
}
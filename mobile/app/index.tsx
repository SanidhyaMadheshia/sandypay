import { useState } from 'react';
import { ScrollView, View } from 'react-native';
import { router } from 'expo-router';
import { SafeAreaView } from 'react-native-safe-area-context';

import { Badge } from '@/components/ui/input';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Text } from '@/components/ui/text';
import { formatAmount, getBalance, parseSessionId } from '@/lib/checkout';

export default function HomeScreen() {
  const [link, setLink] = useState('');
  const [error, setError] = useState('');
  const [vpa, setVpa] = useState('sandy@sandypay');
  const [pin, setPin] = useState('');
  const [balance, setBalance] = useState<number | null>(null);
  const [balanceError, setBalanceError] = useState('');

  async function checkBalance() {
    setBalanceError('');
    try {
      setBalance(await getBalance(vpa.trim().toLowerCase(), pin));
    } catch (e) {
      setBalance(null);
      setBalanceError(e instanceof Error ? e.message : 'Could not load balance');
    }
  }

  function openCheckout() {
    const session = parseSessionId(link);
    if (!session) {
      setError('Enter a valid SandyPay checkout link or session ID.');
      return;
    }
    setError('');
    router.push({ pathname: '/pay', params: { session } });
  }

  return (
    <SafeAreaView className="flex-1 bg-zinc-50 dark:bg-zinc-950" edges={['bottom']}>
      <ScrollView contentContainerClassName="gap-5 p-5">
        <View className="gap-1">
          <Text className="text-3xl font-bold tracking-tight">SandyPay</Text>
          <Text className="text-zinc-500 dark:text-zinc-400">Your sandbox wallet</Text>
        </View>

        <Card>
          <CardHeader>
            <CardTitle>Pay a merchant</CardTitle>
            <CardDescription>Scan a checkout QR or paste a payment link.</CardDescription>
          </CardHeader>
          <CardContent className="gap-3">
            <Button onPress={() => router.push('/scan')}>Scan QR code</Button>
            <Input
              value={link}
              onChangeText={setLink}
              autoCapitalize="none"
              autoCorrect={false}
              placeholder="sandypay://pay?session=cs_…"
              accessibilityLabel="Checkout link"
            />
            <Button variant="outline" onPress={openCheckout}>Continue with link</Button>
            {error ? <Text className="text-sm text-red-600">{error}</Text> : null}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>My bank account</CardTitle>
            <CardDescription>Seeded demo: sandy@sandypay, PIN 1234</CardDescription>
          </CardHeader>
          <CardContent className="gap-3">
            <Input value={vpa} onChangeText={setVpa} autoCapitalize="none" autoCorrect={false} accessibilityLabel="UPI VPA" />
            <Input value={pin} onChangeText={setPin} secureTextEntry keyboardType="number-pad" placeholder="UPI PIN" accessibilityLabel="UPI PIN" />
            <Button variant="secondary" onPress={checkBalance}>Check balance</Button>
            {balance !== null ? <Text className="text-2xl font-semibold">{formatAmount(balance)}</Text> : null}
            {balanceError ? <Text className="text-sm text-red-600">{balanceError}</Text> : null}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>Test instruments</CardTitle>
            <CardDescription>No real money or bank accounts are used.</CardDescription>
          </CardHeader>
          <CardContent className="gap-2">
            <View className="flex-row items-center justify-between">
              <Text>success@sandypay</Text><Badge>success</Badge>
            </View>
            <View className="flex-row items-center justify-between">
              <Text>failure@sandypay</Text><Badge>decline</Badge>
            </View>
            <View className="flex-row items-center justify-between">
              <Text>pending@sandypay</Text><Badge>pending</Badge>
            </View>
          </CardContent>
        </Card>
      </ScrollView>
    </SafeAreaView>
  );
}
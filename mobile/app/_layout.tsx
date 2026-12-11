import '../global.css';

import { useEffect } from 'react';
import { Stack, router } from 'expo-router';
import * as Linking from 'expo-linking';
import { StatusBar } from 'expo-status-bar';
import { SafeAreaProvider } from 'react-native-safe-area-context';

import { parseSessionId } from '@/lib/checkout';

export default function RootLayout() {
  useEffect(() => {
    function open(url?: string | null) {
      if (!url) return;
      const session = parseSessionId(url);
      if (session) router.replace({ pathname: '/pay', params: { session } });
    }
    Linking.getInitialURL().then(open);
    const subscription = Linking.addEventListener('url', ({ url }) => open(url));
    return () => subscription.remove();
  }, []);

  return (
    <SafeAreaProvider>
      <StatusBar style="auto" />
      <Stack screenOptions={{ headerShadowVisible: false, headerTitleStyle: { fontWeight: '600' } }}>
        <Stack.Screen name="index" options={{ title: 'SandyPay' }} />
        <Stack.Screen name="scan" options={{ title: 'Scan QR' }} />
        <Stack.Screen name="pay" options={{ title: 'Confirm payment' }} />
      </Stack>
    </SafeAreaProvider>
  );
}
import { useRef, useState } from 'react';
import { View } from 'react-native';
import { CameraView, useCameraPermissions } from 'expo-camera';
import { router } from 'expo-router';
import { SafeAreaView } from 'react-native-safe-area-context';

import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Text } from '@/components/ui/text';
import { parseSessionId } from '@/lib/checkout';

export default function ScanScreen() {
  const [permission, requestPermission] = useCameraPermissions();
  const [link, setLink] = useState('');
  const [error, setError] = useState('');
  const scanned = useRef(false);

  function open(value: string) {
    const session = parseSessionId(value);
    if (!session) {
      setError('This is not a SandyPay payment QR.');
      scanned.current = false;
      return;
    }
    router.replace({ pathname: '/pay', params: { session } });
  }

  if (!permission) return <View className="flex-1 bg-black" />;

  if (!permission.granted) {
    return (
      <SafeAreaView className="flex-1 bg-zinc-50 p-5 dark:bg-zinc-950">
        <Card>
          <CardHeader>
            <CardTitle>Camera access</CardTitle>
            <CardDescription>SandyPay needs the camera to scan payment QR codes.</CardDescription>
          </CardHeader>
          <CardContent>
            <Button onPress={requestPermission}>Allow camera</Button>
          </CardContent>
        </Card>
      </SafeAreaView>
    );
  }

  return (
    <View className="flex-1 bg-black">
      <CameraView
        style={{ flex: 1 }}
        facing="back"
        barcodeScannerSettings={{ barcodeTypes: ['qr'] }}
        onBarcodeScanned={({ data }) => {
          if (scanned.current) return;
          scanned.current = true;
          open(data);
        }}
      />
      <SafeAreaView className="absolute inset-x-0 bottom-0 p-4" edges={['bottom']}>
        <Card>
          <CardContent className="gap-3 pt-5">
            <Text className="text-zinc-500 dark:text-zinc-400">Or paste a checkout link</Text>
            <Input
              value={link}
              onChangeText={setLink}
              autoCapitalize="none"
              autoCorrect={false}
              placeholder="sandypay://pay?session=cs_…"
            />
            <Button variant="outline" onPress={() => open(link)}>Open checkout</Button>
            {error ? <Text className="text-red-600">{error}</Text> : null}
          </CardContent>
        </Card>
      </SafeAreaView>
    </View>
  );
}
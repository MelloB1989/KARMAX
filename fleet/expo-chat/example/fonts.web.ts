import { useFonts } from 'expo-font';

export function useBundledFonts(): boolean {
  const [loaded, failed] = useFonts({
    'Geist-Regular': require('./assets/fonts/Geist-Regular.ttf'),
    'Geist-Medium': require('./assets/fonts/Geist-Medium.ttf'),
    'Geist-SemiBold': require('./assets/fonts/Geist-SemiBold.ttf'),
    'Geist-Italic': require('./assets/fonts/Geist-Italic.ttf'),
    'GeistMono-Regular': require('./assets/fonts/GeistMono-Regular.ttf'),
  });
  return loaded || failed !== null;
}

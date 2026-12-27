import { StatusBar } from 'expo-status-bar';
import { useEffect, useState } from 'react';
import { Linking, StyleSheet, useColorScheme } from 'react-native';

import { ProbeView } from '@karmax/expo-chat';

const words =
  'This is a made-up answer that arrives word by word, so that the pictures and the video have something to show. Nothing here is real.'.split(' ');

export default function App() {
  const system = useColorScheme();
  const [url, setUrl] = useState<string | null>(null);
  const [count, setCount] = useState(0);

  useEffect(() => {
    Linking.getInitialURL().then(setUrl);
    const sub = Linking.addEventListener('url', (e) => setUrl(e.url));
    return () => sub.remove();
  }, []);

  const scene = url?.match(/[?&]scene=([a-z]+)/)?.[1] ?? 'all';
  const look = url?.match(/[?&]look=([a-z]+)/)?.[1] ?? system;
  const dark = look === 'dark';

  useEffect(() => {
    setCount(0);
    const timer = setInterval(() => setCount((n) => Math.min(n + 1, words.length)), 200);
    return () => clearInterval(timer);
  }, [url]);

  return (
    <>
      <ProbeView style={styles.fill} dark={dark} text={`scene: ${scene}\nlook: ${look}\n\n${words.slice(0, count).join(' ')}`} />
      <StatusBar style={dark ? 'light' : 'dark'} />
    </>
  );
}

const styles = StyleSheet.create({ fill: { flex: 1 } });

const path = require('path');
const { getDefaultConfig } = require('expo/metro-config');

// The module is the folder above: watch it, and resolve what it imports from here.
const root = path.resolve(__dirname, '..');
const config = getDefaultConfig(__dirname);
config.watchFolders = [root];
config.resolver.nodeModulesPaths = [path.resolve(__dirname, 'node_modules')];
config.resolver.extraNodeModules = { '@karmax/expo-chat': root };

module.exports = config;

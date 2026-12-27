const { getDefaultConfig } = require('expo/metro-config');
const path = require('path');

const module_ = path.resolve(__dirname, '..');
const config = getDefaultConfig(__dirname);

// The module is taken from its sources, but react and react-native from here: two of
// them in one app do not work.
config.watchFolders = [module_];
config.resolver.nodeModulesPaths = [path.resolve(__dirname, 'node_modules')];
config.resolver.disableHierarchicalLookup = true;
config.resolver.blockList = [
  new RegExp(`^${module_.replace(/[/\\.]/g, '\\$&')}/(node_modules|build)/.*`),
];
config.resolver.resolveRequest = (context, name, platform) =>
  name === '@karmax/expo-chat'
    ? context.resolveRequest(context, path.join(module_, 'src/index'), platform)
    : context.resolveRequest(context, name, platform);

module.exports = config;

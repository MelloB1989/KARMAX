Pod::Spec.new do |s|
  s.name           = 'ExpoChat'
  s.version        = '0.1.0'
  s.summary        = 'Native chat for agents'
  s.description    = 'Native chat for agents'
  s.author         = ''
  s.homepage       = 'https://github.com/MelloB1989/karmax'
  s.platforms      = { :ios => '16.4' }
  s.swift_version  = '5.9'
  s.source         = { git: '' }
  s.static_framework = true
  s.dependency 'ExpoModulesCore'
  s.pod_target_xcconfig = { 'DEFINES_MODULE' => 'YES' }
  s.source_files = "**/*.{h,m,mm,swift,hpp,cpp}"
end

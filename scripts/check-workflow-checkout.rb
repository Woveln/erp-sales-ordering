#!/usr/bin/env ruby
# frozen_string_literal: true

# 检查 .github/workflows/ci.yml 的接线：任何在 step 里执行仓库内脚本（scripts/）或读取
# Cargo.toml 的 job，都必须在那个 step 之前先 actions/checkout。每个 job 拿的是全新 runner
# 工作区，漏掉 checkout 时脚本会以 exit 127 失败；而 PR 事件下某些 job 被跳过，CI 仍显示成功，
# 这类问题很容易漏到打 Tag 才暴露（2026-12 的 mirror job 就踩过）。
#
# 用法：ruby scripts/check-workflow-checkout.rb [workflow 文件]
# 依赖：Ruby 标准库 yaml（不新增任何依赖）。

require 'yaml'

path = ARGV[0] || '.github/workflows/ci.yml'
unless File.file?(path)
  warn "找不到工作流文件：#{path}"
  exit 2
end

begin
  workflow = YAML.load_file(path)
rescue Psych::SyntaxError => e
  warn "YAML 解析失败：#{e.message}"
  exit 2
end

jobs = workflow['jobs'] || {}
errors = []

jobs.each do |job_name, job|
  steps = job['steps']
  unless steps.is_a?(Array)
    errors << "job `#{job_name}` 没有 steps 数组，无法核对 checkout 接线"
    next
  end

  checkout_at = steps.index do |step|
    step.is_a?(Hash) && step['uses'].to_s.start_with?('actions/checkout')
  end

  steps.each_with_index do |step, index|
    next unless step.is_a?(Hash)

    script = step['run'].to_s
    next unless script.include?('scripts/') || script.include?('Cargo.toml')

    next if checkout_at && checkout_at < index

    label = step['name'] || "第 #{index + 1} 个步骤"
    errors << "job `#{job_name}` 的「#{label}」会执行仓库内脚本或读取 Cargo.toml，" \
              '但该步骤之前没有 actions/checkout（该 job 工作区为空，会 exit 127）'
  end
end

# mirror job 只读代码与拉取镜像，不应拿到 contents:write。
mirror = jobs['mirror']
if mirror.is_a?(Hash) && mirror['permissions'].is_a?(Hash)
  write = mirror['permissions']['contents'].to_s == 'write'
  errors << 'mirror job 不应拥有 contents: write（只需 contents: read + packages: read）' if write
end

if errors.empty?
  puts "工作流接线检查通过：#{jobs.size} 个 job，所有引用仓库文件的步骤之前都有 actions/checkout"
  exit 0
end

warn '工作流接线检查失败：'
errors.each { |message| warn "  - #{message}" }
exit 1

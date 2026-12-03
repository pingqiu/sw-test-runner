# No real provider instance: schema-backed values are entirely mocked.
mock_provider "azurerm" {
  mock_resource "azurerm_resource_group" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120" } }
  mock_resource "azurerm_virtual_network" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Network/virtualNetworks/box" } }
  mock_resource "azurerm_subnet" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Network/virtualNetworks/box/subnets/box" } }
  mock_resource "azurerm_network_security_group" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Network/networkSecurityGroups/box" } }
  mock_resource "azurerm_public_ip" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Network/publicIPAddresses/box", ip_address = "192.0.2.20" } }
  mock_resource "azurerm_network_interface" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Network/networkInterfaces/box" } }
  mock_resource "azurerm_linux_virtual_machine" { defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Compute/virtualMachines/box", os_disk = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-claude04-standing-20261120/providers/Microsoft.Compute/disks/os" } } }
}
variables {
  subscription_id     = "00000000-0000-0000-0000-000000000000"
  resource_group_name = "rg-claude04-standing-20261120"
  name                = "c04-standing"
  operator_cidr       = "192.0.2.1/32"
  ssh_public_key      = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKipVtAhJcCsY55aFCnXJhgbsCM2HTDIOF2GgvLbAVcg test-fixture"
  image_version       = "24.04.202610210"
}
run "spot_box_shape" {
  command = apply
  assert {
    condition     = azurerm_linux_virtual_machine.box.priority == "Spot" && azurerm_linux_virtual_machine.box.eviction_policy == "Deallocate" && azurerm_linux_virtual_machine.box.max_bid_price == -1
    error_message = "the box must be Spot, evicted to Deallocated, max price -1"
  }
  assert {
    condition     = azurerm_linux_virtual_machine.box.size == "Standard_D32ads_v5" && azurerm_linux_virtual_machine.box.os_disk[0].disk_size_gb == 256
    error_message = "plan r0 size / OS disk"
  }
  assert {
    condition     = length(azurerm_linux_virtual_machine.box.identity) == 0
    error_message = "the box must hold no Azure identity (plan r0: no managed identity)"
  }
  assert {
    condition = alltrue([for r in [one([for r in azurerm_network_security_group.box.security_rule : r if r.access == "Allow"])] :
      r.direction == "Inbound" && r.protocol == "Tcp" && r.destination_port_range == "22" && length(coalesce(r.destination_port_ranges, [])) == 0 &&
    r.source_address_prefix == "192.0.2.1/32" && r.priority == 100])
    error_message = "exactly one allow rule: inbound TCP 22 only, from the operator /32 only"
  }
  assert {
    condition = length([for r in azurerm_network_security_group.box.security_rule : r if r.access == "Deny" && r.direction == "Inbound" &&
      r.protocol == "*" && r.source_port_range == "*" && r.destination_port_range == "*" && r.source_address_prefix == "*" && r.destination_address_prefix == "*" &&
    r.priority > 100]) == 1 && length(azurerm_network_security_group.box.security_rule) == 2
    error_message = "a deny-all inbound rule after the SSH allow, and no other rule"
  }
  assert {
    condition     = output.box.public_ip == "192.0.2.20" && output.box.resource_group_name == "rg-claude04-standing-20261120"
    error_message = "output carries the address and RG"
  }
  assert {
    condition     = strcontains(base64decode(azurerm_linux_virtual_machine.box.custom_data), "-ge $(( 60 * 60 ))") && strcontains(base64decode(azurerm_linux_virtual_machine.box.custom_data), "run=$${STANDING_RUN_DIR:-/run/standing}")
    error_message = "idle guard threshold rendered from idle_minutes; per-boot clock under /run"
  }
}
run "existing_rg" {
  command = apply
  variables { create_resource_group = false }
  assert {
    condition     = length(azurerm_resource_group.box) == 0 && azurerm_linux_virtual_machine.box.resource_group_name == "rg-claude04-standing-20261120"
    error_message = "create_resource_group = false must use the given RG and create none"
  }
}
run "rejects_open_ssh" {
  command = plan
  variables { operator_cidr = "0.0.0.0/0" }
  expect_failures = [var.operator_cidr]
}
run "rejects_shared_rg" {
  command = plan
  variables { resource_group_name = "rg-codex02-azure-test-20261029" }
  expect_failures = [var.resource_group_name]
}
run "existing_shared_rg_with_tags" {
  command = plan
  variables {
    create_resource_group = false
    resource_group_name   = "seaweedfs-lab"
    extra_tags            = { owner = "claude04", purpose = "az1-standing", managed_by = "someone-else" }
  }
  assert {
    condition     = length(azurerm_resource_group.box) == 0 && azurerm_linux_virtual_machine.box.resource_group_name == "seaweedfs-lab"
    error_message = "an existing RG is used, not created"
  }
  assert {
    condition     = azurerm_linux_virtual_machine.box.tags["owner"] == "claude04" && azurerm_linux_virtual_machine.box.tags["purpose"] == "az1-standing" && azurerm_linux_virtual_machine.box.tags["managed_by"] == "sw-test-runner"
    error_message = "extra tags are applied, and managed_by stays the module's"
  }
}
run "subnet_traffic_is_opt_in" {
  command = plan
  variables { allow_subnet_traffic = true }
  assert {
    condition = length(azurerm_network_security_group.box.security_rule) == 3 && length([for r in azurerm_network_security_group.box.security_rule : r if
      r.access == "Allow" && r.name == "subnet-to-subnet" && r.priority == 150 && r.source_address_prefix == "10.85.1.0/24" && r.destination_address_prefix == "10.85.1.0/24"]) == 1
    error_message = "with allow_subnet_traffic the one extra rule allows only the subnet to the subnet, ahead of the deny-all"
  }
}
run "joins_an_existing_subnet" {
  command = plan
  variables {
    existing_subnet_id   = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/seaweedfs-lab/providers/Microsoft.Network/virtualNetworks/az1-blk-vnet/subnets/box"
    allow_subnet_traffic = true
  }
  assert {
    condition     = length(azurerm_virtual_network.box) == 0 && length(azurerm_subnet.box) == 0 && length(azurerm_subnet_network_security_group_association.box) == 0
    error_message = "a box joining an existing subnet makes no VNet, subnet or subnet NSG association of its own"
  }
  assert {
    condition     = azurerm_network_interface.box.ip_configuration[0].subnet_id == "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/seaweedfs-lab/providers/Microsoft.Network/virtualNetworks/az1-blk-vnet/subnets/box"
    error_message = "its NIC sits on the given subnet"
  }
}
run "on_demand" {
  command = apply
  variables { priority = "Regular" }
  assert {
    condition     = azurerm_linux_virtual_machine.box.priority == "Regular" && azurerm_linux_virtual_machine.box.eviction_policy == null
    error_message = "Regular = on-demand: no eviction policy (and no max price)"
  }
  assert {
    condition     = length(azurerm_linux_virtual_machine.box.identity) == 0 && length(azurerm_network_security_group.box.security_rule) == 2
    error_message = "on-demand keeps the same hardening (no identity, SSH /32 + deny-all only)"
  }
}
run "rejects_unknown_priority" {
  command = plan
  variables { priority = "Low" }
  expect_failures = [var.priority]
}

run "other_os_image_passes_through" {
  command = plan
  variables {
    image_publisher = "resf"
    image_offer     = "rockylinux-x86_64"
    image_sku       = "9-base"
    image_version   = "9.5.20241118"
    smoke_packages  = ["curl", "jq", "fio", "nvme-cli", "python3"]
  }
  assert {
    condition = azurerm_linux_virtual_machine.box.source_image_reference[0].publisher == "resf" && azurerm_linux_virtual_machine.box.source_image_reference[0].offer == "rockylinux-x86_64" && azurerm_linux_virtual_machine.box.source_image_reference[0].sku == "9-base" && azurerm_linux_virtual_machine.box.source_image_reference[0].version == "9.5.20241118"
    error_message = "the image reference must come from image_publisher/image_offer/image_sku/image_version"
  }
  assert {
    condition     = strcontains(base64decode(azurerm_linux_virtual_machine.box.custom_data), "  - nvme-cli\n") && !strcontains(base64decode(azurerm_linux_virtual_machine.box.custom_data), "build-essential")
    error_message = "cloud-init must install exactly smoke_packages"
  }
}

run "default_image_and_packages_unchanged" {
  command = plan
  assert {
    condition     = azurerm_linux_virtual_machine.box.source_image_reference[0].publisher == "Canonical" && azurerm_linux_virtual_machine.box.source_image_reference[0].offer == "ubuntu-24_04-lts" && azurerm_linux_virtual_machine.box.source_image_reference[0].sku == "server"
    error_message = "default image must stay Canonical Ubuntu 24.04 server"
  }
  assert {
    condition     = strcontains(base64decode(azurerm_linux_virtual_machine.box.custom_data), "packages:\n  - ca-certificates\n  - curl\n  - jq\n  - fio\n  - nvme-cli\n  - dmsetup\n  - linux-tools-azure\n  - build-essential\n  - python3\nwrite_files:")
    error_message = "default cloud-init package list must render byte-identical to the previous literal list"
  }
}

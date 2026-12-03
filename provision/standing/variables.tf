variable "subscription_id" {
  description = "Subscription UUID the box lives in; the controller pins it and scopes every Azure call to it."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$", var.subscription_id))
    error_message = "subscription_id must be a UUID."
  }
}
variable "resource_group_name" {
  description = "The standing box's RG. When created here (create_resource_group = true) it must be its own rg-<seat>-standing-<date>; an existing RG may be shared, and teardown removes only this module's resources (tag them with extra_tags)."
  type        = string
  validation {
    condition     = can(regex("^rg-[a-z0-9]+-standing-[0-9]{8}$", var.resource_group_name)) || !var.create_resource_group
    error_message = "Use rg-<seat>-standing-<yyyymmdd>: the standing box never shares a run RG."
  }
}
variable "create_resource_group" {
  type    = bool
  default = true
}
variable "location" {
  type    = string
  default = "westus2"
}
variable "name" {
  description = "Box name; also the tag value standing_box."
  type        = string
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{0,23}$", var.name))
    error_message = "name must be a short lower-case slug."
  }
}
variable "priority" {
  description = "Spot (default: evicted to Deallocated, max price -1) or Regular (on-demand, e.g. while spot quota is pending)."
  type        = string
  default     = "Spot"
  validation {
    condition     = contains(["Spot", "Regular"], var.priority)
    error_message = "priority must be Spot or Regular."
  }
}
variable "vm_size" {
  type    = string
  default = "Standard_D32ads_v5"
}
variable "operator_cidr" {
  description = "Only this workstation egress IPv4 /32 may connect to SSH."
  type        = string
  validation {
    condition     = can(cidrnetmask(var.operator_cidr)) && endswith(var.operator_cidr, "/32")
    error_message = "SSH admission requires an IPv4 /32, never a public range."
  }
}
variable "ssh_public_key" {
  description = "Public key of a key pair made for this box only; the private key stays on the workstation."
  type        = string
  validation {
    condition     = can(regex("^(ssh-ed25519|ssh-rsa) [A-Za-z0-9+/=]+( .*)?$", trimspace(var.ssh_public_key))) && !strcontains(var.ssh_public_key, "PRIVATE")
    error_message = "Supply an OpenSSH public key, never a credential blob."
  }
}
variable "ssh_user" {
  type    = string
  default = "swtest"
}
variable "image_version" {
  description = "Exact image version of image_publisher/image_offer/image_sku (default Canonical Ubuntu 24.04 server); no latest alias."
  type        = string
  validation {
    condition     = can(regex("^[0-9]+[.][0-9]+[.][0-9]+$", var.image_version))
    error_message = "Pin a numeric image version."
  }
}
variable "os_disk_gib" {
  type    = number
  default = 256
}
variable "idle_minutes" {
  description = "Idle guard: no SSH session and no /run/standing/job-* marker for this long -> stop."
  type        = number
  default     = 60
  validation {
    condition     = var.idle_minutes >= 15 && var.idle_minutes <= 240
    error_message = "idle_minutes must be 15..240."
  }
}
variable "network_cidr" {
  type    = string
  default = "10.85.0.0/16"
}
variable "subnet_cidr" {
  type    = string
  default = "10.85.1.0/24"
}

variable "extra_tags" {
  description = "Tags added to every resource (for example owner and purpose in a shared RG); standing_box and managed_by are always the module's."
  type        = map(string)
  default     = {}
}

variable "existing_subnet_id" {
  description = "Join this existing subnet (another standing box's subnet_id output) instead of making a VNet, subnet and subnet NSG association; the subnet's NSG then governs this box too."
  type        = string
  default     = ""
}

variable "allow_subnet_traffic" {
  description = "Allow all inbound traffic from the subnet to the subnet (two boxes talking over the real network); off by default."
  type        = bool
  default     = false
}
variable "image_publisher" {
  description = "Marketplace image publisher. Default Ubuntu 24.04; other distributions (for example resf/rockylinux-x86_64/9-base, Debian/debian-12/12-gen2) for smoke cells on other operating systems."
  type        = string
  default     = "Canonical"
}
variable "image_offer" {
  type    = string
  default = "ubuntu-24_04-lts"
}
variable "image_sku" {
  type    = string
  default = "server"
}
variable "smoke_packages" {
  description = "Packages cloud-init installs. The default is the Ubuntu set; a non-Debian image needs its own names (no linux-tools-azure or build-essential on RHEL-family images)."
  type        = list(string)
  default     = ["ca-certificates", "curl", "jq", "fio", "nvme-cli", "dmsetup", "linux-tools-azure", "build-essential", "python3"]
  validation {
    condition     = length(var.smoke_packages) > 0 && alltrue([for p in var.smoke_packages : can(regex("^[a-z0-9][a-z0-9.+_-]*$", p))])
    error_message = "List at least one package; plain package names only."
  }
}
